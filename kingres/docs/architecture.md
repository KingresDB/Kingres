<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Build KingresDB on extensions, not on a deep fork

**Short answer:** Build KingresDB as a thin fork of a stable PostgreSQL branch, with a small number of core patches and most of the sharding and ledger logic in extensions. The name "KingresDB" is fine from a trademark standpoint, provided the word "Postgres/PostgreSQL" and the Slonik logo do not appear in the name, domain or logo. The recommended base is `REL_18_STABLE` (PostgreSQL 18.7 is the latest GA release as of 2026-11-14), with PG19, whose GA is scheduled for 2026-11-19, as the next option ([PostgreSQL versioning policy](https://www.postgresql.org/support/versioning), [PG19 RC1](https://www.postgresql.org/about/news/postgresql-19-rc-1-released-3409/)). The historical evidence shows that deep sharding forks (Postgres-XL, Greenplum) fall years behind upstream, while Citus stays in sync because it is built as an extension ([Cloudberry vs Greenplum](https://cloudberry.apache.org/docs/introduction/cbdb-vs-gp-features), [Postgres-XL, Wikipedia](https://en.wikipedia.org/wiki/Postgres-XL)). For sharding, the recommendation is to rebuild the Citus architecture conceptually (not by copying code, because of the AGPL): a central catalog, a fixed and large number of hash buckets, a query path built on `planner_hook` and CustomScan, distributed transactions with 2PC, bucket movement with logical replication, and per-group HA with Patroni. Every server hosts a writable primary and a client router, so reads and writes are accepted on any node while each bucket keeps a single writer. For the blockchain feature, "blockchain" has three different meanings. The recommendation is to first build tamper-evident ledger tables with an external digest (the Microsoft SQL Ledger pattern), then add external signing and anchoring, and to start multi-node consensus only with a specific consortium use case. For the panel, the Couchbase architecture (a local agent + an elected orchestrator + etcd used only for leader election + a single REST API; the shard map lives in PostgreSQL itself on the "map group") with a Vue interface and a Go backend is a suitable pattern, and no PostgreSQL sharding product with a Couchbase-like panel was found in the research notes; this is a real gap in the market. Everything ships as one installable package, and every node serves the same panel, as in Couchbase.

## Reading guide: fact, recommendation, and items that need verification

This document separates three kinds of statements. Statements that have a source (URL) are "documented fact". Statements marked **[Recommendation]** are the author's inferences and design decisions and have no direct source. Statements marked **[Needs verification]** are either background knowledge that was not confirmed in the research notes, or known gaps; they must be checked against code or documentation before being relied on. None of the "needs verification" items should be treated as fact. This document is not legal advice.

## Where the implementation departs from this document

This document is the research and the original design. Decisions taken while building are recorded as ADRs and design notes, and where they contradict a paragraph below, they win. The departures so far:

| Topic | This document proposed | What was built | Record |
|---|---|---|---|
| Failover engine | Patroni bundled in the package, with an etcd member embedded in `kingresd` | Standby management and failover inside `kingresd`, fenced by leases granted by a majority of the cluster's servers. Neither Patroni nor etcd is shipped | [ADR 0021](adr/0021-failover-in-kingresd.md), [design/ha-phase5.md](design/ha-phase5.md) |
| Manager leader election | Taken from etcd | The manager leader is the `kingresd` on the server that hosts the primary of the map group | [ADR 0018](adr/0018-manager-leader-follows-the-map-group-primary.md) |
| Where cluster state is kept | Catalog tables of the map group and etcd | A system database, `kingres_system`, on the map group | [ADR 0019](adr/0019-cluster-state-in-a-system-database.md) |
| Metrics | A bundled single-binary store (Prometheus or VictoriaMetrics) | No bundled store: `kingresd` keeps a short in-memory history for the panel's charts and exposes `/metrics` for an external Prometheus | [ADR 0020](adr/0020-no-bundled-metrics-store.md) |
| Panel framework | React | Vue 3 | [ADR 0017](adr/0017-vue-for-the-web-panel.md) |
| Licence of KingresDB's own code | The PostgreSQL License, as upstream | The GNU Affero General Public License, version 3 only. PostgreSQL's code keeps the PostgreSQL License | [ADR 0024](adr/0024-agpl-for-kingresdb-code.md) |
| PostgreSQL majors | Based on PostgreSQL 18, with a port to 19 on a new branch later | One source of every extension that builds and is tested against 18 and 19; a product branch per major with the same core patches and the same KingresDB directories. Both majors are built: the first release is made for 18 and 19 at the same time | [ADR 0023](adr/0023-one-extension-source-for-several-majors.md) |
| Package and unit name | `kingresdb`, `kingresdb.service` | Package `kingres`, unit `kingres.service`; client programs carry a `kingres-` prefix | [packaging/README.md](../packaging/README.md) |
| Internal traffic between servers | Decided when needed | An internal HTTP API with mutual TLS on its own port, under a cluster certificate authority created at cluster creation | [design/control-plane-3.md](design/control-plane-3.md) |
| Placement of standbys | Chained: every server hosts one primary and the standby of a neighbor | As proposed; details, including what a two-server cluster can and cannot do, are in the phase 5 design | [design/ha-phase5.md](design/ha-phase5.md) |

Paragraphs below that mention Patroni, etcd or a bundled metrics store are kept as the record of what was considered.

## Fork and rebrand: a stable branch, a limited patch set, and a name without "Postgres"

### Branch choice and mirror mechanics

PostgreSQL ships one major release per year, each release is supported for 5 years, and minor releases come at least every 3 months. Version 18 is supported until 2030-11-14, and version 14 reached EOL on 2026-11-12 with its final minor release, 14.25 ([versioning policy](https://www.postgresql.org/support/versioning)). PG19 is at RC2 and its GA is scheduled for 2026-11-19 ([PG19 RC1](https://www.postgresql.org/about/news/postgresql-19-rc-1-released-3409/)). The official clone URL is `https://git.postgresql.org/git/postgresql.git`, and github.com/postgres/postgres is a mirror ([Docs: git](https://www.postgresql.org/docs/current/git.html)).

**[Recommendation]** Start from `REL_18_STABLE`; stable branches receive only fixes and low-risk changes, whereas `master` means chasing unreleased changes. If the team can wait a few days, PG19 after GA gives the longest support horizon (about 2031). Suggested mechanics: a remote named `upstream` pointing at postgres/postgres; a pure mirror branch (fast-forward only) for each stable branch; KingresDB changes on a separate branch with periodic rebases onto minor tags (for example `REL_18_x`); new code in separate directories in the style of `contrib/`; and each core change as a small, documented commit so the patch series stays reviewable. The reason for preferring rebase: the Postgres-XL team reported that merging upstream master produced far more conflicts than expected, and they had to rebase onto a later commit first ([Working towards Postgres-XL 9.5](https://enterprisedb.com/blog/working-towards-postgres-xl-95)). This is an empirical reason, not official PostgreSQL policy; the primary sources that were accessible give no guidance on private branches ([Developer FAQ](https://wiki.postgresql.org/wiki/Developer_FAQ)). **[Needs verification]** The exact branch names (`REL_18_STABLE`, `REL_19_STABLE`) were not confirmed on github.com/postgres/postgres; check them with `git branch -r` after cloning. The existence of `REL_19_STABLE` is still unconfirmed, and the list of breaking changes in version 19 (release-19.html) was not read.

### License and trademark

The PostgreSQL License permits use, modification and distribution "for any purpose", provided the copyright notices, the license text and both disclaimer paragraphs are retained in all copies ([PostgreSQL License](https://www.postgresql.org/about/licence/)). The marks "Postgres", "PostgreSQL" and the Slonik logo are registered trademarks of the PostgreSQL Community Association of Canada. A factual statement that your software is "derived from PostgreSQL" is allowed without approval, but using these marks in a company name, product name or domain requires permission, which is granted "at their sole discretion" ([Trademark policy](https://www.postgresql.org/about/policies/trademarks)). The suggested attribution wording from the policy itself is: "Postgres, PostgreSQL and the Slonik Logo are trademarks or registered trademarks of the PostgreSQL Community Association of Canada, and used with their permission" ([Trademark policy](https://www.postgresql.org/about/policies/trademarks)).

**[Recommendation]** Keep the `COPYRIGHT` file untouched and add a copyright line for KingresDB; write "derived from PostgreSQL" in the documentation; do not use Slonik or the name Postgres in the domain or logo. The policy prohibits use "on competing products, that is, databases derived from PostgreSQL", yet the same document permits the phrase "derived from" as a factual statement; the interaction of these two clauses is ambiguous, and no source was found that clarifies it. **[Needs verification]** Before public release, have legal counsel review this clause.

### Rebrand checklist

No authoritative source was found for a list of rebrand points, so everything below is **[Recommendation] and [Needs verification]** by grepping the real tree. Likely places to change: `PACKAGE_NAME`/`PACKAGE_STRING` in `configure.ac` and `project()` in `meson.build` (both files carry the version; the Beta3 stamp commit in PG19 changed both, according to [this mirror](https://forger.sitiv.fr/open-dsi/postgres/src/tag/REL_19_BETA1)), the `version()` banner, the `--version` output, the service and installer names, and the documentation title. Suggested items to keep: the meaning of `PG_VERSION_NUM` and `PG_MAJORVERSION`, the `pg_config` output for PGXS, the ABI check in `PG_MODULE_MAGIC`, the names of the `postgres/psql/initdb/pg_dump` binaries, protocol version v3, and respect for `CATALOG_VERSION_NO` when changing the catalog. Reason: drivers and extensions detect capabilities from these. Expose the KingresDB version through a separate function (for example `kingres_version()`) and only append to `version()`. Which drivers parse `version()` strictly has not been checked. Babelfish shows that behavior changes (the wire protocol) can be made with added hooks instead of renaming the core ([Babelfish hooks](https://www.babelfishpg.org/docs/internals/postgresql-hooks)).

### The pattern of existing forks: a small patch set plus extensions

The data show one pattern: deep forks fall behind. Greenplum is based on PG 9.4; Apache Cloudberry 2.x is on PG 14 and the main branch is on PG 16, and the upgrade from 14.4 to 16.9 brought in more than 5,700 upstream commits ([Cloudberry vs Greenplum](https://cloudberry.apache.org/docs/introduction/cbdb-vs-gp-features), [Cloudberry 2025 review](https://cloudberry.apache.org/blog/apache-cloudberry-2025-review.md)). YugabyteDB stayed on PG11 until v2025.1 and then moved to PG15, with a mixed-version online upgrade ([YugabyteDB moves beyond PG11](https://www.yugabyte.com/blog/yugabytedb-moves-beyond-postgresql-11/)). By contrast, OrioleDB, Babelfish and Percona pg_tde all have a small, published patch set plus extensions, and they aim to upstream their patches ([Supabase acquires Oriole](https://supabase.com/blog/supabase-acquires-oriole), [babelfishpg.org](https://babelfishpg.org/source/), [Percona PGConf EU 2025](https://www.postgresql.eu/events/pgconfeu2025/sessions/session/7191/slides/807/PGConf%20EU%202025%20Riga%20TDE%20slides.pdf)). Citus also reduced the cost of tracking PG versions by restructuring into an extension (secondary source: [Percona](https://www.percona.com/blog/your-datas-not-safe-until-its-tde-safe-heres-how/)). **[Recommendation]** This is where the first architectural decision is made: a limited, documented core patch set, with the sharding and ledger logic in extensions.

### Build and test tooling

Both meson and autoconf are still maintained. The meson documentation requires Meson and Ninja, plus Perl `IPC::Run` for TAP tests. The workflow is: `meson setup build`, `meson configure -Dcassert=true`, `ninja`, `meson test`, and `-Dtap_tests` for TAP ([Docs: meson](https://www.postgresql.org/docs/current/install-meson.html)). The developer FAQ recommends building with `--enable-cassert --enable-debug` ([Developer FAQ](https://wiki.postgresql.org/wiki/Developer_FAQ)). For Windows, a 2023 report on pgsql-hackers says the meson problems were only with MSYS2 and that MSVC worked well, but it may be outdated ([hackers thread](https://www.postgrespro.com/list/id/3e9b9c1934d02d7236bc880515058415@postgrespro.ru)). **[Recommendation]** On your Windows 11 machine, WSL2 (Ubuntu) or Docker is the lowest-risk everyday path, and the MSVC build should be a compatibility job in CI; CI should include a Linux matrix with `-Dtap_tests=enabled -Dcassert=true`, a Windows job, and a nightly job that merges the latest upstream stable tag and runs the full test suite. **[Needs verification]** The official Windows installation page for the current version returned a 404 error; the current Windows build requirements for PG18/19 have not been confirmed.

## Sharding: rebuild the Citus architecture conceptually and build the router path first

### The key decision: an extension, not changes to the executor

Citus is a pure extension and uses `planner_hook`, CustomScan, `ExecutorRun` hooks, xact callbacks (pre-commit, post-commit, abort), a utility hook for DDL and COPY, and a maintenance background worker (deadlock detection, 2PC recovery, cleanup) ([Citus distributed README](https://raw.githubusercontent.com/citusdata/citus/main/src/backend/distributed/README.md)). Citus 14.0 (February 2026) brought PG18 support, and the 14.x line covers versions 16 through 18 ([Citus 14.0](https://www.citusdata.com/updates/v14-0/)). According to PGXN metadata, Citus is licensed under AGPL-3 ([PGXN](https://pgxn.org/dist/citus/12.1.5)), so **[Recommendation]** rebuild the concepts and do not copy code, unless AGPL is acceptable to you.

The Timescale lesson is a warning: multi-node was deprecated in version 2.13 and removed in 2.14 (February 2024), because only about 1% of deployments used it and every new feature needed extra multi-node work ([MultiNodeDeprecation.md](https://github.com/jnidzwetzki/timescaledb/blob/4f096c0800a51b19e30f842733f75441c1752e47/docs/MultiNodeDeprecation.md)). The PostgreSQL wiki likewise says sharding forks lag behind community versions and require a lot of code change ([Built-in Sharding](https://wiki.postgresql.org/wiki/Built-in_Sharding)). The conclusion **[Recommendation]**: keep sharding in a layer that has the least entanglement with the core.

### Catalog and bucket mapping

Citus keeps the shard mapping in five catalog tables on the coordinator: `pg_dist_partition` (distributed tables, method, key, `colocationid`), `pg_dist_shard` (hash range), `pg_dist_placement` (the `groupid` object), `pg_dist_node` and `pg_dist_colocation`. The important point is that placements refer to a `groupid` and not a host, so failover changes only `pg_dist_node`; and `shouldhaveshards=false` drains a node during rebalance ([Citus metadata tables](https://docs.citusdata.com/en/stable/develop/api_metadata.html)). Couchbase uses 1024 vBuckets with CRC32, and the Cluster Manager sends the map to clients; each replica is a separate set placed on a different node ([Couchbase vBuckets](https://docs.couchbase.com/server/current/learn/buckets-memory-and-storage/vbuckets.html)).

**[Recommendation]** Choose a fixed, large number of buckets (the implemented default is 128, because each bucket is stored as one hash partition; see [design/shard-mvp.md](design/shard-mvp.md). The research notes suggested, for example, 1024 or more) when creating the cluster, because changing N means a complete resplit; that way rebalance is only the movement of whole buckets, not a rehash. The suggested catalog design (the names are suggestions):

```sql
CREATE SCHEMA kingres;

CREATE TABLE kingres.node (
  node_id int PRIMARY KEY, group_id int NOT NULL, host text, port int,
  role text CHECK (role IN ('primary','replica')),
  is_active bool DEFAULT true, should_have_shards bool DEFAULT true,
  server_group text           -- rack / zone
);

CREATE TABLE kingres.dist_table (
  relid regclass PRIMARY KEY, method text,      -- hash | reference | schema
  dist_column text, colocation_id int, replica_count int
);

CREATE TABLE kingres.bucket_map (
  colocation_id int, bucket int, group_id int NOT NULL,
  state text,                 -- active | moving | orphan
  PRIMARY KEY (colocation_id, bucket)
);

CREATE TABLE kingres.colocation (
  colocation_id int PRIMARY KEY, bucket_count int,
  dist_column_type regtype, dist_collation oid
);

CREATE TABLE kingres.task (
  task_id bigserial PRIMARY KEY, kind text, state text, -- pending|running|paused|failed|done
  payload jsonb, progress jsonb, error text, created_at timestamptz
);
```

The bucket function: `bucket = hash(key) % N`, using the `hashint4extended`/`hashtextextended` functions and a fixed seed, so that coordinator routing is consistent with a local `PARTITION BY HASH (MODULUS N, REMAINDER r)` on the worker. **[Needs verification]** The details of the partitioning hash function (the seed and `hash_combine64`) come from background knowledge; check them in `src/backend/partitioning/partbounds.c`. The Citus default of 32 shards has also not been confirmed. An alternative to Citus: shards are plain `tbl_<shardid>` tables, with a 32-bit hash space divided into N contiguous ranges. Consistent hashing with vnodes and range sharding (useful for range scans, but with a hotspot risk) are rejected because a fixed bucket count is the simplest model for rebalancing and replica placement.

### Map nodes: the data mapping inside PostgreSQL itself

**[Recommendation]** The source of truth for the data mapping is the catalog tables above (`kingres.node`, `kingres.dist_table`, `kingres.bucket_map`, `kingres.colocation`, `kingres.task`), kept on a "map group": one PostgreSQL primary with one or two synchronous replicas (quorum commit) and automatic failover with Patroni. This is the same role the coordinator plays in Citus (group 0). No separate Raft store is built for the map; etcd (which Patroni needs anyway) holds only leader election and node health. Reason: one fewer component to build and keep coordinated, and a map change happens in the same PostgreSQL transaction as the rest of the metadata.

Design rules (all **[Recommendation]**):

- **The unit of mapping is the bucket, not the row.** With N=1024 the whole map is about a thousand rows per colocation group, it is cached in the memory of every routing node, and each query only computes `hash(key) % N`. Row-to-node mapping (directory-based) is rejected because the mapping table grows as large as the data itself and every query needs an extra lookup.
- **One map group, several readable copies.** The map is synchronized to the other nodes (eventually all nodes) so that each one can route queries. Writes to the map happen only from the primary of the map group and are propagated to the others with 2PC; otherwise two nodes could hold two different maps.
- **Map versioning.** Every change gets a monotonic `map_version` number. The routing node sends its cached version to the worker along with the query; if the worker no longer holds the relevant bucket, it returns a "stale map" error, and the router reloads the map and retries the query.
- **Behavior during a map group failure.** Until the map group's failover completes, rebalance, distributed DDL and topology changes stay paused. Ordinary queries continue on the other routing nodes using the cached map.
- **A shard group's failover must not depend on writing to the map.** `bucket_map` points to `group_id`, not a host, so the bucket map does not change on failover. The router reads each group's current primary from etcd/Patroni and `kingres.node` is updated later; this way a simultaneous failure of the map group and a shard group does not lock up routing. **[Needs verification]** This behavior must be tested with a prototype and a simultaneous-failure test.

### Query path

Citus divides the planner into layers: fast-path router (equality on the distribution key, without `standard_planner()`), router (pruning to one shard), recursive planning (subqueries that cannot be pushed down, as intermediate results), pushdown (colocated joins), the logical multi-shard planner, and the combine planner ([Citus distributed README](https://raw.githubusercontent.com/citusdata/citus/main/src/backend/distributed/README.md)). Single-shard routing rewrites the SQL to the shard table and the worker runs it with the ordinary PG planner ([Citus query processing](https://docs.citusdata.com/en/stable/develop/reference_processing.html)). **[Recommendation]** The MVP should be only the router layer (`planner_hook` + CustomScan + a connection pool to the workers), followed by pushdown of colocated tables and aggregates, with the multi-shard optimizer layer deferred until it is needed. The `postgres_fdw` path plus partitioning needs less code but is weak at shard-aware pruning, parallel async execution over many shards, and distributed DML/2PC; **[Recommendation]** use it only for the first prototype. **[Needs verification]** The details of the adaptive executor (slow start of connections, `citus.max_adaptive_executor_pool_size`) were not confirmed.

### Distributed transactions: 2PC, without a global snapshot at the start

Citus says cross-node transactions are atomic, durable and consistent but do not have full distributed snapshot isolation; the maintenance daemon performs 2PC recovery and distributed deadlock detection ([Citus README](https://raw.githubusercontent.com/citusdata/citus/main/src/backend/distributed/README.md)). In PG, `PREPARE TRANSACTION` is the XA-style first phase and `max_prepared_transactions` defaults to 0, so it must be raised and the server restarted; a prepared transaction holds locks and, if orphaned, blocks VACUUM ([PG two-phase docs](https://www.postgresql.org/docs/current/two-phase.html)). In Citus mode, Patroni sets `max_prepared_transactions` to `2*max_connections` if it is not configured ([Patroni Citus](https://patroni.readthedocs.io/en/latest/citus.html)).

For global visibility, the "Global snapshots" patches (Clock-SI, from 2018-05-01) on pgsql-hackers did not make it into the core ([thread index](https://postgrespro.ru/list/thread-id/2385436)), and Postgres Pro Shardman does this with a CSN snapshot based on a physical clock in a patched PG ([Shardman architecture](https://postgrespro.com/docs/shardman/17/tutorial-arch)). **[Recommendation]** Three options in order of complexity: (a) 2PC only, with Read Committed in each shard and no global snapshot promise; (b) a Postgres-XL-style GTM/timestamp oracle, with a SPOF and added latency; (c) CSN/HLC with a core patch. Start with (a) and accept the documented anomaly "a cross-shard read may see a partially committed distributed transaction"; single-shard transactions are fully correct. (c) only after the rest has stabilized. **[Needs verification]** The Citus prepared-transaction naming pattern (`citus_<groupid>_<pid>_<xid>_<n>`), the `pg_dist_transaction` table and the reconciliation algorithm in `transaction_recovery.c` come from background knowledge, as does the wait-for graph for distributed deadlock.

### Bucket movement and rebalance

Citus performs movement with logical replication (the source is the publisher, the destination is the subscriber); the write lock is short and held only for the metadata flip, and movement without blocking reads/writes has been supported since Citus 11.0. Moves are sequential by default (`citus.max_background_task_executors_per_node` defaults to 1), and tables need a replica identity for this (a primary key or a unique key that includes the distribution column) ([Citus cluster management](https://docs.citusdata.com/en/stable/admin_guide/cluster_management.html)). Couchbase also balances its vBuckets; each transfer has backfill, book-keeping and takeover phases, transfers are sequential so that a stopped rebalance can resume, the concurrent-transfer limit is 1 to 64 with a default of 4, swap rebalance moves data only between the nodes involved when the number of added and removed nodes is equal, and every run has a JSON report ([Couchbase Rebalance](https://docs.couchbase.com/server/current/learn/clusters-and-availability/rebalance.html)).

**[Recommendation]** Rebalance design for KingresDB: the unit of work is a "move bucket" with one row in `kingres.task`; the steps are (1) create the destination shard and schema, (2) create a slot and publication at the source and a subscription with `copy_data=true` at the destination, (3) wait until the lag is near zero, (4) lock writes at the source, (5) drain the remaining WAL, (6) change `bucket_map` and synchronize it, (7) drop the old shard with a deferred cleanup record, because failures leave orphaned shards behind. Features: sequential and resumable execution, a concurrency cap (default 4), a JSON report for every run, a plan preview (similar to `get_rebalance_table_shards_plan`), Couchbase 7.6-style bucket/table ranking (0 to 1000), and a single cluster-wide rebalance lock. **[Needs verification]** Logical replication does not carry DDL, sequences and TRUNCATE the way it carries data (this is general knowledge), and the `shard_transfer_mode` options were not checked.

### HA, replication, DDL and backup

For Citus, Patroni treats each group as a separate Patroni cluster with its own `citus.group` (coordinator = 0), sets `synchronous_mode` to quorum if it is not configured, keeps `pg_dist_node` updated after a failover, and during a switchover temporarily pauses that group's traffic on the coordinator ([Patroni Citus](https://patroni.readthedocs.io/en/latest/citus.html)). **[Recommendation]** Each shard group is a Patroni cluster or equivalent; the coordinator is also made HA with Patroni, and the metadata is synchronized to all nodes so any node can plan a query, while DDL goes through only one path; quorum-type commit with `synchronous_standby_names = 'ANY 1 (...)'` to prevent loss of acknowledged commits; and 2PC recovery after failover. **[Needs verification]** The fencing design and the persistence of in-doubt transactions after failover come from background knowledge.

For DDL (**[Recommendation]**): resolve the relation in `ProcessUtility_hook`, run the statement, and repeat it on the shard tables of all workers inside a single 2PC transaction. Limitations (**[Needs verification]**, background knowledge): unique and foreign keys are allowed only when they include the distribution column or point to a reference table; global identifiers use per-node sequence ranges, Snowflake-style IDs or UUIDv7; global backup uses `pg_create_restore_point()` on every node after blocking distributed commits (the `citus_create_restore_point` pattern). Reference tables are copied to all nodes and writes to them use 2PC ([Citus README](https://raw.githubusercontent.com/citusdata/citus/main/src/backend/distributed/README.md)).

### Writes on any node: a primary on every server plus a router on every node

**[Recommendation]** This whole subsection is a design decision with no direct source. The goal is that a client can connect to any server in the cluster and both read and write ("multi-master" from the client's point of view), without giving up strong consistency.

**What "multi-master" means here.** Every server accepts writes, but each bucket still has exactly one writable primary at any moment; a write that arrives at a server that does not own the bucket is forwarded to the owner. There is no conflict resolution, because two nodes never write the same bucket concurrently. Conflict-resolving active-active replication, where several nodes write the same rows and conflicts are resolved afterwards (the pgEdge Spock / EDB PGD model listed in the examples table), is rejected for KingresDB: it gives up strong consistency, and it has no single commit order per shard, which the ledger's hash chain depends on.

**Part 1: every server hosts a primary (chained placement).** With N servers there are N shard groups. Server *i* runs one PostgreSQL instance that is the primary of group *i*, and one instance per configured replica that is a standby of a neighboring group (for `replica_count = 1`, the standby of group *i-1*). Each instance has its own port and data directory. The members of the map group are placed on servers in the same way. Rules:

- The primary and the standbys of one group never share a server, and when `server_group` (rack/zone) is set, never share a server group.
- Because metadata is synchronized to all nodes (phase 5), every primary can plan and route any statement: buckets it owns run locally, other buckets are forwarded to the owning group's primary through the connection pool, and multi-shard writes use 2PC as described above.
- When server *i* fails, Patroni promotes group *i*'s standby on its neighbor. That neighbor then runs two primaries and carries roughly double the write load until server *i* returns, so capacity planning must leave headroom. After recovery, the panel offers a "restore preferred primaries" action that switches each group back to its home server.

**Part 2: a client router in every agent.** `kingres-agent` on each server also listens on one well-known client port and proxies PostgreSQL connections. It does not parse SQL; it only chooses a target instance, and the SQL-aware routing is done by the primary it forwards to.

- The read-write port forwards to the local primary when it is healthy, and otherwise to any healthy primary taken from the etcd/Patroni state. A client therefore gets a writable session from any server, including one whose local primary is down or has been demoted.
- An optional read-only port forwards to a local standby, for reads that tolerate replication lag. Read-your-writes is not guaranteed on this port when replication is asynchronous.
- Clients can still list several servers in the connection string for client-side failover; libpq supports multiple hosts and `target_session_attrs` ([libpq connection docs](https://www.postgresql.org/docs/current/libpq-connect.html)).

**What can be done from where:**

| Operation | Any server, router port | Primary instance directly | Standby instance directly |
|---|---|---|---|
| Reads | Yes | Yes | Yes (may lag if asynchronous) |
| Writes, single-shard and multi-shard | Yes | Yes | No (standbys are read-only) |
| DDL on distributed tables | Yes, forwarded to the map group primary | Yes, forwarded to the map group primary | No |
| Topology changes and rebalance | Only through the manager API (panel or CLI) | Only through the manager API | Only through the manager API |

DDL and topology changes pause while the map group is failing over; reads and writes continue with the cached map. Before phase 5 (no metadata on the other nodes yet), all clients must connect through the map group primary.

**Costs.** A write to a bucket owned by another server takes one extra network hop. Two or more instances per server split that server's memory (`shared_buffers`, work memory, connection slots). Every primary keeps pooled connections to every other primary, so the number of connections grows with the square of the number of servers and the pool needs per-node limits. **[Needs verification]** Running several Patroni-managed instances on one host, the pool sizing, and the behavior of the router during a switchover must be confirmed with a prototype and failure tests.

## Blockchain: tamper-evident ledger tables first, consensus last

### Three meanings of "blockchain model"

The notes divide the term into three models: model 1, a centralized tamper-evident ledger (a hash chain or Merkle tree, with an external digest); model 2, a multi-node permissioned blockchain database (Raft/BFT consensus and deterministic execution); model 3, anchoring a digest to a public chain or a timestamp authority. **[Recommendation]** These form three separate phases, and the honest answer is that consensus is needed only when several mutually distrusting parties write to shared data without a trusted operator ([Wüst & Gervais](https://eprint.iacr.org/2017/375)). Microsoft also says its ledger allows verification of centrally hosted data "without the complexity and performance cost of network consensus" ([MS Learn ledger overview](https://learn.microsoft.com/en-us/sql/relational-databases/security/ledger/ledger-overview)). QLDB reached end of support on 2025-07-31 and AWS pointed to Aurora PostgreSQL with pgAudit and Database Activity Streams, which provides auditing but not cryptographic verifiability ([AWS DB blog](https://aws.amazon.com/blogs/database/migrate-an-amazon-qldb-ledger-to-amazon-aurora-postgresql/)). The reading of "low market demand" from this episode is the author's inference.

### Phase 1: a ledger table with a block structure similar to SQL Ledger

The documented reference pattern: in SQL Server/Azure SQL Ledger, the rows changed in each transaction are placed into a Merkle tree using SHA-256; the transaction roots become the root of a Merkle block; the block hash = hash(block root, previous block hash); and the digest is simply the hash of the latest block. There are two table types: updatable (with a history table) and append-only. A block is closed at 100K transactions, and `sp_generate_database_ledger_digest` closes the open block. Microsoft states explicitly that an admin with control of the machine can edit the files; the ledger does not prevent this, it guarantees detection ([ledger overview](https://learn.microsoft.com/en-us/sql/relational-databases/security/ledger/ledger-overview), [blocks view](https://learn.microsoft.com/sql/relational-databases/system-catalog-views/sys-database-ledger-blocks-transact-sql)). Oracle blockchain tables are insert-only with a hash chain, deletion is possible only after a retention period, and they have `verify_rows` and delegate signing; there are 32 system chains per instance ([DBMS_BLOCKCHAIN_TABLE](https://docs.oracle.com/en/database/oracle/oracle-database/23/arpls/dbms_blockchain_table.html)). The reason Oracle uses multiple chains (reducing contention) is an inference.

Implementation options in PostgreSQL. Documented: hash-chain triggers using `pgcrypto digest()` are simple and restrict UPDATE/DELETE writes with exceptions and grants, but a privileged user can rewrite rows, and the remedy is a periodic checkpoint to an external destination ([AppMaster guide](https://appmaster.io/blog/tamper-evident-audit-trails-postgresql)). A custom WAL resource manager uses `RegisterCustomRmgr` in `_PG_init`, IDs 128 to 255 (with `RM_EXPERIMENTAL_ID` for development; the id of a released module is registered on the PostgreSQL wiki list of custom resource managers), and the module must remain in `shared_preload_libraries` as long as its WAL records exist ([PG docs custom-rmgr](https://www.postgresql.org/docs/19/custom-rmgr.html)). **[Recommendation]** A comparison (all the mechanical statements below are **[Needs verification]** against the PG documentation): (a) row trigger: simple, but bypassed with `session_replication_role` or `DISABLE TRIGGER`, and it serializes writes at the chain tail; (b) `XACT_EVENT_PRE_COMMIT` to compute the transaction's Merkle root before commit, with block membership determined after commit based on commit order (commit LSN or a ledger sequence taken under a lock); (c) logical decoding output for an out-of-band block builder (asynchronous, and the ledger sits outside the transactional guarantee); (d) a custom rmgr or table AM in the fork, the strongest option: the ledger record is in the WAL, is replicated to standbys, and the chain state is reconstructed in crash recovery. Recommendation: for the MVP, path (b) plus a block-builder background worker; for a production product, forbid UPDATE/DELETE/TRUNCATE/DROP in the core, not only through triggers, and protect the ledger catalogs even from superusers, except through the ledger code path.

Table and API design **[Recommendation]**:

```sql
CREATE TABLE accounts (id bigint, owner text, balance numeric)
  WITH (ledger = append_only);          -- or ledger = updatable (history table + view)

-- hidden columns: ledger_txid, ledger_seq_in_tx, ledger_start, ledger_end

CREATE TABLE kingres.ledger_blocks (
  height bigint PRIMARY KEY, prev_hash bytea, tx_merkle_root bytea,
  block_hash bytea, ts timestamptz, hash_version smallint, signature bytea
);
CREATE TABLE kingres.ledger_tx (
  ledger_txid bigint PRIMARY KEY, block_height bigint, tx_index int,
  merkle_root bytea, user_name name, client_sig bytea
);

SELECT kingres.ledger_generate_digest();        -- close the open block and return (height, hash)
SELECT * FROM kingres.ledger_verify(digests);   -- recompute and report inconsistencies
SELECT kingres.ledger_inclusion_proof('accounts', pk);  -- Merkle path + block header
SELECT kingres.ledger_consistency_proof(d1, d2);        -- RFC 6962 style
```

Block structure: header = {height, prev_hash, merkle_root over the transaction hashes, timestamp, server signature, `hash_version`}. Canonical serialization (**[Recommendation]**): typed, length-prefixed encoding of the column values in catalog order, with a version tag, independent of `DateStyle`, `extra_float_digits`, `bytea_output` and locale; a hash must never be computed over a cast to text; leaf and node domain separation with the prefixes 0x00/0x01 as in RFC 6962. Block closing: by size (the pattern: 100K transactions in SQL Ledger), by time, or on a digest request. Compatibility bounds: version the hash format with `hash_version` so that `pg_upgrade`, dump/restore and logical replication do not break it.

### Phase 2: signing and external anchoring

The only thing that defeats an internal inserter is periodically anchoring the digest to an independent root of trust. Documented options: OpenTimestamps (calendar servers aggregate hashes into a Merkle tree and commit the root to Bitcoin; it gives only an upper bound on time, with an accuracy of about 2 hours) and RFC 3161 (a TSA signature, common in EU legal settings) ([IETF draft-fassbender-scitt-time-anchor](https://datatracker.ietf.org/doc/html/draft-fassbender-scitt-time-anchor-07)); Microsoft places the digest in an immutable blob, Confidential Ledger or WORM storage ([MS Learn](https://learn.microsoft.com/en-us/sql/relational-databases/security/ledger/ledger-overview)); pg_credereum writes block hashes into an Ethereum contract ([GitHub](https://github.com/postgrespro/pg_credereum)). For a third party to verify inclusion without trusting the server, the tile-based transparency log model (tiles of 256 hashes and a signed checkpoint) is the reference pattern ([transparency.dev](https://transparency.dev/articles/tile-based-logs/), [C2SP sunlight](https://www.github.com/C2SP/C2SP/blob/main/sunlight.md)).

**[Recommendation]** Phase 2: an ed25519 client signature over the canonical transaction payload, with public keys registered in the catalog and key rotation; a server signature over each block with the key in an HSM/KMS and the key-id in the header; scheduled export of the digest to at least two independent destinations (WORM such as S3 Object Lock + one of OpenTimestamps or a TSA) and a witness copy held by auditors (as a defense against split-view); and an independent verifier CLI that does not trust the DB. **[Needs verification]** ed25519 in standard pgcrypto (probably not supported; in the fork, libsodium or OpenSSL can be linked), the semantics of S3 Object Lock, and the cost of Ethereum gas were not checked. An honest limitation: a superuser, the files, restoring an older backup and replacing the binary cannot be prevented; the only defense is an external digest and verification off the host.

### Phase 3: multi-node with consensus

**Note of 2026-11-28:** phase 8 takes this up in a narrower form (agreement on checkpoints, not replicated SQL); see [design/phase8-multinode-ledger.md](design/phase8-multinode-ledger.md) and ADR 0033. The text below is the research as written.

IBM Research (VLDB 2019) built a blockchain relational database by modifying PostgreSQL (about 4,000 lines of C): two designs, order-then-execute (OE) and execute-order-in-parallel (EOP), with SSI based on block height, a block containing a number, transactions, the previous hash, its own hash and the orderer's signature, stored in an append-only `pgBlockstore` file and a `pgLedger` catalog; the reported throughput is about 1,800 TPS for OE and 2,700 TPS for EOP versus about 800 TPS for serial execution, and BFT-SMaRt drops from about 3,000 to 650 TPS as orderers are added ([arXiv 1903.01919 (ar5iv)](https://ar5iv.labs.arxiv.org/html/1903.01919)). Their determinism restrictions: restrictions on time/random/sequence functions, a required `ORDER BY` on the primary key for `LIMIT/FETCH`, and a ban on `xmin/xmax` in WHERE and on `SELECT *`. No maintained public implementation of this prototype was found; Kwil (PostgreSQL + CometBFT) and Chromia/Postchain are live application-chain examples that run plain PostgreSQL next to a consensus engine ([kwil-db](https://github.com/kwilteam/kwil-db), [Chromia node docs](https://docs.chromia.com/intro/about/architecture/node)). CometBFT requires that the post-block state be a function only of the previous state and the block, and if validators holding more than one third of the voting power disagree on the app hash, consensus halts ([CometBFT ABCI requirements](https://github.com/cometbft/cometbft/blob/main/spec/abci/abci++_app_requirements.md)).

**[Recommendation]** Start phase 3 only with a specific consortium use case. First OE on a deterministic subset of SQL: the contract = allow-listed PL/pgSQL, volatile functions forbidden, `now()` replaced with block time, identifiers derived from block height + transaction index, ordering with Raft (CFT) and then CometBFT through an ABCI sidecar for BFT (embedding BFT inside the postmaster is much harder), and app hash = ledger head + a state checkpoint hash. Evaluate EOP only after OE works. Sources of nondeterminism that must be removed or virtualized **[Needs verification]**: `random()`, `gen_random_uuid`, sequences, unordered scans, floating point and locale-dependent collation (pinned ICU or the C collation), parallel query, hash-aggregate ordering, visibility that depends on VACUUM/xmin, extension versions; all nodes must have identical binaries and settings.

### Interaction with sharding

No source was found for a ledger on sharded PG; this design space is open. The only documented reference: Chromia scales with independent sidechains in clusters ([Chromia docs](https://docs.chromia.com/intro/about/architecture/node)). **[Recommendation]** Each shard group has its own chain and digest (no global serialization point), and the map group (coordinator) stores each shard's head hash in its catalog and builds an "upstream chain" or a Merkle tree over the shard head hashes so that a single global digest exists for anchoring. A 2PC transaction records its global ID and prepared hash in the block of every participating shard; an inclusion proof = the local Merkle path + the shard's block header + the inclusion of that header in the aggregate digest. A simpler alternative, but limited to the commit rate of a single node: a global chain with a single sequencer.

## Management panel: the Couchbase pattern with a local agent, an elected orchestrator and a single REST API

### The Couchbase reference pattern

Every Couchbase node has two processes: the babysitter (not cluster-aware; it starts and restarts processes) and ns-server. The Master Services module (the orchestrator) has only one active instance at any moment, determined by election, and manages failover, rebalance and adding/removing buckets; periodic node heartbeats are the basis of auto-failover ([Cluster Manager](https://docs.couchbase.com/server/current/learn/clusters-and-availability/cluster-manager.html)). Metadata is kept in Chronicle, an Apache-2.0-licensed Raft implementation ([couchbase/chronicle](https://github.com/couchbase/chronicle)). The Web Console and the CLI are both clients of one REST API on port 8091 (and 18091 with TLS), with endpoints such as `POST /controller/addNode`, `/controller/rebalance`, `/controller/failOver` and `/controller/startGracefulFailover` ([rebalance REST](https://docs.couchbase.com/server/current/rest-api/rest-cluster-rebalance.html)). The auto-failover safety rules in the 8.0 documentation: enabled by default with a timeout of 120 seconds (minimum 1 second via REST, maximum 3600), `maxCount` defaulting to 1, a quorum requirement, no automatic failover for a bucket without a replica, the counter reset by a rebalance, and auto-failover always being hard ([Automatic Failover](https://docs.couchbase.com/server/current/learn/clusters-and-availability/automatic-failover.html)). Stats are served from Prometheus with the `/prometheus_sd_config` discovery endpoint and the "External Stats Reader" role ([Prometheus setup](https://docs.couchbase.com/server/current/manage/monitor/set-up-prometheus-for-monitoring.html)).

### Proposed architecture (recommendation)

**[Recommendation]** This section is an inference from the patterns above. Three layers: (1) On each node, `kingres-agent` plays the babysitter role: start/stop, `pg_basebackup` for a new replica, promote and `pg_rewind`; the agent must not be a worker inside postgres because it would restart with postgres and could not start it. (2) `kingres-manager` with an elected leader (the orchestrator role) that is itself stateless: it reads and writes the desired state (nodes, bucket map, replica count, task status) in the catalog tables of the map group (see the "Map nodes" section), and it takes manager leader election and node health from the same etcd that Patroni uses. No separate Raft store is built for the map; the cost is that until the map group's failover completes, rebalance and topology changes stay paused. (3) API: the external REST API is defined first, by hand, in `kingres/api/openapi.yaml`, and both the Go server and the TypeScript client are written against that contract ([ADR 0016](adr/0016-go-backend-react-frontend-openapi-first.md)); an internal RPC layer between agents and the manager is decided when it is needed. The split into a web component and an API component follows the VTAdmin pattern ( two components, vtadmin-web and vtadmin-api, with HTTP and gRPC, [VTAdmin architecture](https://vitess.io/docs/24.0/reference/vtadmin/architecture/)). Operations should run as durable tasks with an ID, a state machine (pending, running, paused, failed, done), idempotent steps and per-bucket progress. Security: TLS, token/session, RBAC (admin, ops, read-only, stats-reader), and an append-only audit log. Stack: a Go backend, a Vue 3 + TypeScript frontend (the project owner chose Vue over the React originally proposed here; ADR 0017), charts with ECharts or uPlot, and a graph library for the topology view; no source was gathered for choosing these libraries. Time series go in Prometheus/VictoriaMetrics next to the server, not inside the DB itself (so that no load is added to the monitored database).

Engine data: `pg_stat_replication`, `pg_stat_wal_receiver`, `pg_replication_slots`, `pg_stat_database`, `pg_stat_activity`, `pg_stat_statements`, `pg_database_size`, `pg_prepared_xacts` (for pending 2PC, [PG docs](https://www.postgresql.org/docs/current/two-phase.html)) and the KingresDB catalog tables. **[Needs verification]** The column names of these views come from background knowledge and must be checked against the documentation of the base version. The Citus pattern for engine primitives: `citus_shards`, `citus_stat_activity`, `citus_lock_waits`, `get_rebalance_table_shards_plan` ([Citus metadata](https://docs.citusdata.com/en/stable/develop/api_metadata.html)); Citus has no user interface, so the SQL layer is all there is. KingresDB should ship similar views along with the panel.

### One package, and a panel on every node

**[Recommendation]** This subsection is a design decision. The goal is the Couchbase experience: install one package on a server and that node has everything it needs; open that server's own panel to create a cluster or join one. In Couchbase, every node runs the same cluster-manager processes and the Web Console and CLI are both clients of the node's REST API (see "The Couchbase reference pattern" above); CockroachDB likewise serves its DB Console from every node.

**What the package contains.** One package (named `kingres` as built), built as a `.deb` and a Docker image; an `.rpm` is not built, see [the limitations](guide/limitations.md) (Linux first; a Windows server package is out of scope for the first releases, and development on Windows uses WSL2 or Docker):

- The PostgreSQL fork binaries and the `kingres_shard` and `kingres_ledger` extensions.
- `kingresd`, one Go binary that contains the agent (instance lifecycle), the manager, the client router, the REST API, and the web panel as embedded static files. `kingres-agent` and `kingres-manager` in the architecture above are roles inside this one binary, not separate installs.
- The standalone ledger verifier, and `kingres-cli`, the command-line client of the REST API (`kingres/control-plane/cmd/kingres-cli`; it calls only the REST API).
- *(Not built; superseded by [ADR 0021](adr/0021-failover-in-kingresd.md).)* An etcd member embedded in `kingresd`, so that no separate etcd install is needed; etcd publishes a Go package for embedding a server ([etcd embed package](https://pkg.go.dev/go.etcd.io/etcd/server/v3/embed)).
- *(Not built; superseded by [ADR 0021](adr/0021-failover-in-kingresd.md).)* Patroni with its Python runtime, bundled inside the package. The alternative is to implement failover natively in the agent and drop the Python dependency; that is more work and is only worth doing if bundling Python proves to be a packaging problem.
- *(Not built; superseded by [ADR 0020](adr/0020-no-bundled-metrics-store.md).)* A single-binary metrics store (Prometheus or VictoriaMetrics) for the panel's charts.

One systemd unit (`kingres.service` as built) runs `kingresd`, which starts and supervises the local PostgreSQL instances. The node exposes one panel/REST port, one read-write client port and one optional read-only client port; instance, etcd and metrics ports are internal.

**First run.**

1. After installation the service starts in an "uninitialized" state: no PostgreSQL instance exists yet, and the panel shows only a setup wizard.
2. The administrator opens the panel on that server and chooses one of two paths.
3. **Create a new cluster:** set the administrator account, data paths and memory quotas, and choose the features to enable (sharding, ledger, default replica count). The agent initializes the map group primary and the first shard group primary and starts a single-member etcd.
4. **Join an existing cluster:** enter the address of any existing node and the administrator credentials. The node registers with the manager leader, receives the cluster certificates and configuration, creates the primary of a new shard group and the standby of a neighboring group, and appears on the Servers page as "pending rebalance". As in Couchbase, adding a node and rebalancing are two separate steps; data moves only when the administrator starts a rebalance.

`kingres-cli` has no command for the two paths: the first-run setup of a node is done in the wizard or with `kingres-cli api call initCluster` and `joinCluster` (they are authenticated by the setup token, not by a sign-in).

**A panel on every node, with two scopes.**

- **This server.** Local instances and their roles, service status, disk, memory and CPU, local logs, local settings (data paths, memory quota), restart or stop of local instances, and "leave cluster". These pages work even when the node is standalone or cut off from the rest of the cluster.
- **Cluster.** The pages in the table below. They are identical from whichever node they are opened on, because cluster state lives in the map group catalog and etcd, not in the node serving the panel. A mutating cluster operation received by a node that is not the manager leader is forwarded to the leader, so there is no dedicated panel server and no single point of failure for management.

A single node is a valid deployment: a PostgreSQL-compatible server with its panel. Replicas and sharding can be added later by joining more nodes.

**Feature settings.** The Settings page lets the administrator enable the sharding extension and the ledger extension independently (the first enable requires a restart, because the extensions are loaded through `shared_preload_libraries`), and set the default replica count and synchronous or asynchronous replication. Each table is then plain, distributed, ledger, or both. The ledger cannot be turned off for a table once it is on, because that would defeat tamper evidence.

**Security of setup.** An uninitialized node must not be claimable by anyone who can reach its port: the wizard requires a one-time setup token written to a root-readable file at install time, and by default listens only on localhost until the token is used. Joining requires administrator credentials, and node-to-node traffic uses mutual TLS with a cluster CA created at cluster init.

**[Needs verification]** How embedded etcd membership should grow as nodes join (how many voting members, and learners for the rest), bundling Patroni with a Python runtime in `.deb`/`.rpm`, the licenses of every bundled component, the resulting package size, and the rolling-upgrade procedure (minor upgrades one node at a time after a switchover; major PostgreSQL upgrades are a separate procedure) all need to be confirmed before the packaging work starts.

### Databases, users and servers in the panel

**[Recommendation]** This subsection is a design decision. It defines the three management areas an administrator uses most: creating a database with its sharding, replication and ledger settings (the equivalent of creating a bucket in Couchbase), managing users and access, and seeing all servers with their join and sharding status.

**Databases page: create a database like a bucket.** The page lists every database with its size, bucket distribution, replication health, ledger status (last verified block) and activity. "Create database" opens one dialog with four groups of settings:

| Group | Settings | Can it change later? |
|---|---|---|
| General | Name, owner role, encoding and collation, connection limit | Owner and connection limit: yes. Encoding and collation: no |
| Sharding | Off or on; bucket count (default 128, see [design/shard-mvp.md](design/shard-mvp.md)) | Sharding can be turned on later. The bucket count is fixed at creation, as the number of vBuckets is in Couchbase |
| Replication | Durability level: asynchronous, synchronous (quorum), or synchronous with apply. The replica count is a cluster setting (decision 6) and is shown here read-only | Durability: yes. The replica count is changed in the cluster settings and is followed by a rebalance |
| Ledger | Off; opt-in per table; or on by default for every new table (append-only or updatable). Digest interval and, from phase 7, the anchoring target | It can be turned on later. It cannot be turned off for a table that already has it |

What happens on "Create": the manager runs one durable task that creates the database on every group, installs the `kingres_shard` and `kingres_ledger` extensions in it as selected, records the settings in a cluster-level registry, and applies the durability level. The durability level maps to PostgreSQL's `synchronous_commit` setting, which can be set per database ([PostgreSQL docs: synchronous_commit](https://www.postgresql.org/docs/current/runtime-config-wal.html#GUC-SYNCHRONOUS-COMMIT)). Tables that are not distributed live on one home group (by default the map group). Because the `kingres.*` catalog tables exist once per database, the registry of databases lives in a small system database on the map group:

```sql
-- in the kingres_system database on the map group
CREATE TABLE kingres.database (
  datname name PRIMARY KEY, sharding bool, bucket_count int,
  durability text,                      -- async | sync | sync_apply
  ledger_mode text,                     -- off | opt_in | append_only | updatable
  created_by name, created_at timestamptz
);
```

Each database has a detail view with its tables and their type (plain, distributed, reference, ledger), the distribution key, a "distribute table" action, and "drop database" behind a type-the-name confirmation. **[Needs verification]** `CREATE DATABASE` cannot run inside a transaction block, so it cannot be part of a 2PC; the task must be idempotent and clean up a partially created database. This must be checked against the base version.

**Security page: users and access.** One list of accounts, not two: panel accounts are PostgreSQL roles, and the panel signs a user in by authenticating against PostgreSQL.

- **Cluster roles** are memberships in four built-in roles: `kingres_admin` (everything, including users), `kingres_ops` (servers, rebalance, failover; no user management), `kingres_readonly` (view only) and `kingres_stats` (metrics only).
- **Database users**: create, edit, disable and drop roles; password and expiry; login and connection limit; role membership.
- **Access**: a grant matrix per database, schema and table that issues `GRANT` and `REVOKE`, with three templates (read-only on a database, read-write on a database, database owner).
- **Network access**: allowed client networks, TLS required or not (the `pg_hba.conf` rules, applied on every node), and client certificates.
- **Audit**: an append-only log of sign-ins and of every administrative action taken through the panel, CLI or REST API.
- **Ledger rights**: who may generate digests and run verification. No role, including `kingres_admin`, can turn the ledger off for a table.

Roles and grants are propagated to every group through the same path as DDL. **[Needs verification]** Role propagation must carry the stored password verifier rather than the plaintext password, and the exact mechanism must be checked. External identity providers (LDAP, OIDC) are out of scope for the first releases.

**Servers page: every server, joining, and sharding status.** One row per server with: address, status badge (LIVE, SUSPECT, DRAINING, DECOMMISSIONING, DEAD, or PENDING REBALANCE for a server that has joined but holds no data yet), server group, the instances it runs and their roles (for example "primary of group 3, standby of group 2"), the number of buckets it holds as primary and as replica per database, data size, replication lag, CPU, memory and disk, version and uptime. Actions: add server (enter the new server's address and its setup token; the same join as in the first-run wizard, started from an existing node), remove server (drain, then rebalance), failover, and "restore preferred primaries". A banner shows when a rebalance is needed or running, with its progress. Selecting a server opens the Shards page filtered to that server.

REST endpoints for these three areas (names are **[Recommendation]**): `GET/POST /databases`, `GET/PATCH/DELETE /databases/{name}`, `GET /databases/{name}/tables`, `GET/POST /roles`, `PATCH/DELETE /roles/{name}`, `GET/POST/DELETE /grants`, `GET/PUT /settings/network-access`.

### Pages and REST API

| Page | Content | Reference pattern |
|---|---|---|
| This server | Local instances and roles, service status, disk/memory/CPU, local logs and settings, leave cluster | Couchbase (per-node console) |
| Databases | List and create databases with sharding, replication and ledger settings; tables per database | Couchbase Buckets |
| Dashboard | Cluster health, counts of under-replicated and unavailable items, alerts | CockroachDB Cluster Overview |
| Servers | Node table with status badges (LIVE/SUSPECT/DRAINING/DECOMMISSIONING/DEAD), server group, add/remove/failover | Couchbase, CockroachDB |
| Shards | Bucket-by-node matrix with primary/replica role and size | Couchbase vBucket map |
| Replication | Topology graph, lag, slots | Patroni `/cluster` |
| Rebalance | Plan preview, progress, historical reports | Couchbase Rebalance |
| Failover | Manual and auto settings (timeout, maxCount) | Couchbase |
| Ledger | Verification status, last verified block, inconsistencies, digests | (new design) |
| Query workbench, Security, Settings, Logs | Queries, users/roles/certificates/audit, settings, logs | Couchbase |

Documented interface examples: CockroachDB groups nodes by locality, shows the states LIVE/SUSPECT/DRAINING/DECOMMISSIONING/DEAD, and considers a node dead after 5 minutes without liveness ([CockroachDB Cluster Overview](https://docs.cockroachlabs.com/docs/stable/ui-cluster-overview-page)); the TiDB Dashboard is served inside PD and has a Key Visualizer (a traffic heatmap) ([TiDB Dashboard](https://docs.pingcap.com/tidb/v4.0/dashboard-intro)). **[Recommendation]** Adopt all three patterns: a node table with badges, a heatmap for hotspots, and an under-replicated counter at the top level.

The Patroni REST API (`/cluster`, `/switchover`, `/failover`, `/reinitialize`, `/config`) is a usable pattern for HA operations ([Patroni REST API](https://patroni.readthedocs.io/en/latest/rest_api.html)). Proposed endpoints (the names are a **[Recommendation]**): `GET /api/v1/cluster`, `GET/POST /nodes`, `POST /nodes/{id}/add`, `POST /nodes/{id}/remove`, `POST /nodes/{id}/failover` (hard or graceful), `GET /shards`, `GET /shards/{id}`, `POST /rebalance/plan`, `POST /rebalance`, `POST /rebalance/stop`, `GET /tasks`, `GET /tasks/{id}`, `GET /replication`, `PUT /settings/replica-count`, `PUT /settings/auto-failover`, `GET /ledger/status`, `POST /ledger/verify`, `POST /query`, `GET /audit`, `GET /alerts`; plus `kingres-cli`, which calls only the REST API. **[Recommendation]** The Couchbase safety rules transfer directly: quorum, no automatic failover without a replica, a cap on the number of failovers with a reset after rebalance, and manual failover in ambiguous cases. **[Needs verification]** The actual Web Console pages, server groups, durability and the details of couchbase-cli were not checked; read the 8.0 documentation before implementing (some of the cited REST pages were for versions 6.0/7.0).

### Reusable code and licenses

Chronicle (Apache-2.0) is usable only if you use Erlang. pgwatch version v5.1.0 (16 March 2026) is under BSD-3-Clause ([pkg.go.dev](https://pkg.go.dev/github.com/cybertec-postgresql/pgwatch/v5)). The Pigsty license is reported inconsistently across sources (Apache-2.0 according to the official documentation, AGPLv3 on an older page) ([Pigsty license](https://pigsty.io/docs/about/license)). The ClusterControl license is also reported inconsistently ([PostgreSQL wiki Monitoring](https://wiki.postgresql.org/wiki/Monitoring)). The ns_server license was not visible on the fetched page; read `LICENSE.txt` before any use. **[Needs verification]** The licenses of VTAdmin, TiDB Dashboard and Patroni (MIT in background knowledge) have not been confirmed; for CockroachDB, study it only and do not copy.

## Existing examples and the 2026 landscape

### Sharding and distribution

| System | Type | Status (November 2026) | Lesson for KingresDB |
|---|---|---|---|
| Citus 14.x | Extension, AGPL-3 | Active, PG 16-18, 14.1 with a Major.Minor cycle ([v14.1](https://www.citusdata.com/updates/v14-1/)) | The main architectural reference |
| Azure elastic clusters | Managed Citus | GA around 2025, PG18 with Citus 14.0 ([Azure docs](https://docs.azure.cn/en-us/postgresql/elastic-clusters/concepts-elastic-clusters)) | The expectation model for managed-service users |
| Postgres Pro Shardman | Patched PG, commercial | Active, docs for 14/17/18; etcd + BiHA + CSN snapshot ([architecture](https://postgrespro.com/docs/shardman/17/tutorial-arch)) | Global snapshot design |
| YugabyteDB | PG layer over DocDB | PG15 from v2025.1 ([PG15 features](https://docs.yugabyte.com/stable/api/ysql/pg15-features/)) | The cost of upgrading a fork |
| Apache Cloudberry | MPP fork | 2.1.0 in April 2026, still incubating; the Greenplum repository is archived ([incubation report](https://cloudberry.apache.org/blog/apache-cloudberry-incubation-report-202605)) | Deep fork = falling behind |
| Postgres-XL | Core fork | Last release 2018, development stopped ([Wikipedia](https://en.wikipedia.org/wiki/Postgres-XL)) | GTM = SPOF; a failure example |
| TBase/OpenTenBase | XL fork, BSD-3 | 2026 activity not confirmed ([Tencent/TBase](https://github.com/Tencent/TBase)) | Study only |
| TimescaleDB multi-node | Extension | Removed in 2.14 (February 2024) | The maintenance tax of every feature |
| SPQR | External router | v3.0 (June 2026) with a distributed table and 2PC for DDL; used at Yandex ([GitHub](https://github.com/pg-sharding/spqr)) | Control plane pattern |
| PgDog | Rust proxy, AGPL-3.0 | Active, pre-1.0, resharding with logical replication ([docs](https://docs.pgdog.dev/)) | Resharding pattern |
| Multigres | External router, Apache-2.0 | Alpha, single shard; horizontal sharding is still in the future ([Supabase](https://supabase.com/blog/multigres-v0-1-alpha)) | Too early |
| Neki (PlanetScale) | Router + standard PG | Preview, each shard has one primary and at least two replicas ([Neki](https://planetscale.com/blog/introducing-neki)) | HA topology pattern |
| pgcat | Proxy | Experimental sharding; the repository is waiting/stagnant (secondary source) ([RepoPilot](https://repopilot.app/r/postgresml/pgcat)) | Ignore |
| pgEdge Spock / EDB PGD 6.x | Multi-master | Spock under the PostgreSQL license since September 2025; PGD 6.4.0 in May 2026 ([pgEdge](https://www.pgedge.com/blog/pgedge-goes-open-source), [PGD 6.4.0](https://www.enterprisedb.com/docs/pgd/latest/rel_notes/pgd_6.4.0_rel_notes/)) | HA/geo, not data sharding |
| Aurora Limitless / DSQL | Managed | GA ([AWS](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/limitless-architecture.html)) | Sharded/reference/standard classes |

The common pattern of the routers: online resharding with logical replication without a core patch, and none of them has cross-shard ACID transactions with a global snapshot; this gap is exactly where a fork could add something. CockroachDB abandoned its open core in November 2024 and introduced an Enterprise license with a 10M dollar revenue threshold ([Cockroach Labs](https://www.cockroachlabs.com/blog/enterprise-license-announcement/)), which is a warning for open-core positioning. **[Needs verification]** The license columns and shard model of some cells in the research notes' comparison table (for example the licenses of Greenplum/Cloudberry, YugabyteDB, SPQR and Postgres-XL) came from background knowledge and were not included in this document. Not checked: EDB Advanced Server, openGauss, TDSQL-PG, Spanner PG, PL/Proxy, Pgpool-II, ShardingSphere.

### Ledger and blockchain

| System | Model | Status | Notes |
|---|---|---|---|
| Azure SQL / SQL Server Ledger | Model 1 | Commercial, the most complete documented design | Phase 1 pattern ([MS Learn](https://learn.microsoft.com/en-us/sql/relational-databases/security/ledger/ledger-overview)) |
| Oracle blockchain tables | Model 1 | Commercial | Retention and signing ([Oracle](https://docs.oracle.com/en/database/oracle/oracle-database/23/arpls/dbms_blockchain_table.html)) |
| immudb | Model 1, its own engine with the PG protocol | Active, v1.11.0 on 2026-04-23 with a focus on PG compatibility ([release notes](https://docs.immudb.io/master/releasenotes)) | Not PostgreSQL; license not confirmed |
| pg_credereum | Model 1+3, PG10 only | Effectively abandoned since 2018 (GPL-3.0, "not production-ready") ([GitHub](https://github.com/postgrespro/pg_credereum)) | Study the idea, do not use |
| IBM Blockchain Relational DB | Model 2, PG fork | Research prototype; no maintained public version found ([arXiv](https://arxiv.org/pdf/1903.01919)) | OE/EOP pattern |
| Kwil DB | Model 2, PG + CometBFT | Repository exists; PostgreSQL since v0.7 (March 2024) ([post](https://medium.com/kwildb/kwil-v0-7-open-source-postgresql-appchains-253470233827)) | 2026 activity and license not confirmed |
| Chromia / Postchain | Model 2 | Live; each dapp has its own chain ([docs](https://docs.chromia.com/intro/about/architecture/node)) | License and TPS not confirmed |
| BigchainDB | Model 2, NoSQL | Discontinued ([DB-Engines](https://db-engines.com/en/system/BigchainDB%3BDrizzle%3BLeanXcale%3BTigris)) | A failure example |
| Amazon QLDB | Managed ledger | End of support 2025-07-31 | AWS: Aurora PostgreSQL + pgAudit |
| Alibaba LedgerDB | Model 1 | VLDB 2020 paper; current availability not confirmed ([paper](https://www.vldb.org/pvldb/vol13/p3138-yang.pdf)) | bAMT, clue index |
| Dolt / DoltLite | Versioned SQL with a prolly tree, MySQL-compatible | Dolt 2.0, DoltLite beta in August 2026 ([DoltHub](https://dolthub.com/blog/2026-08-31-doltlite-beta)) | Structure-sharing Merkle pattern; not a blockchain |
| Veritas, FalconDB, BlockchainDB, GlassDB | Research | Papers ([Veritas CIDR](https://www.vldb.org/cidrdb/2019/veritas-shared-verifiable-databases-and-tables-in-the-cloud.html)) | Code status not found |

Analytical conclusion: the only live Model 2 products on PostgreSQL are application-chain platforms that pass transactions through their own layer rather than arbitrary SQL; the IBM approach is the only one that keeps PG's full transactional semantics, and it is only a research prototype (the inference of the notes' author). immudb's pivot to PG compatibility and the abandonment of pg_credereum suggest a market preference for model 1 with an external digest (inference).

### Management panel

Panel references: the Couchbase Web Console (REST on 8091, [UI docs](https://docs.couchbase.com/server/7.6/manage/manage-ui/manage-ui.html)); the CockroachDB DB Console (on every node); the TiDB Dashboard (inside PD); VTAdmin (separate API and web); Patroni (REST and patronictl without a UI); pgwatch and Pigsty for monitoring. None of the PG sharding systems reviewed has a Couchbase-like panel; the closest are the portals of Multigres, Neki and Azure. Not checked: the yugabyted UI, MongoDB Ops Manager, ScyllaDB Manager, StackGres, CloudNativePG, pgAdmin, PMM.

## Repository layout, roadmap and risks

### Proposed repository layout (recommendation)

This is the layout that was adopted when implementation started (2026-11-14); it replaces an earlier sketch that kept PostgreSQL in a `postgres/` subdirectory. The repository root is the PostgreSQL tree itself, so that rebasing onto upstream never touches a path prefix, and everything KingresDB adds is either an extension under `contrib/` or lives under `kingres/`. The authoritative description is [dev/repository-layout.md](dev/repository-layout.md).

```
<repository root>            # the PostgreSQL source tree, branch kingres-18 on tag REL_18_7
  contrib/kingres_shard/    # sharding extension (planner hook, CustomScan, catalog, node connections)
  contrib/kingres_ledger/   # ledger extension (capture trigger, Merkle and block hashing, protection hook)
  kingres/
    api/                     # openapi.yaml: the REST contract of the panel
    control-plane/           # Go: agent, manager, client router, REST API, CLI
    web/                     # Vue 3 + TypeScript panel
    verifier/                # standalone CLI for verifying digests and proofs
    packaging/               # the single kingres package: deb, Docker image, systemd unit, release script
    dev/                     # build and test scripts
    docs/                    # architecture.md, design/, adr/, dev/, research/, worklog.md
```

### Phased roadmap (recommendation)

**Phase 0 (foundation):** fork, mirror, branching, minimal rebrand, CI, COPYRIGHT and attribution, legal review of the name. **Phase 1 (sharding MVP):** extension skeleton, catalog, `create_distributed_table` with N buckets, node registry, router/fast-path planner with CustomScan and a connection pool. **Phase 2:** DML and DDL propagation, 2PC and a recovery worker, reference tables, scan and aggregate pushdown. **Phase 3 (panel MVP):** agent, manager (state in the map group catalog, leader election with etcd), REST API and read-only Dashboard/Servers/Shards pages, monitoring with Prometheus, the single installable package and the first-run wizard (create or join a cluster). **Phase 4:** bucket movement with logical replication, task engine and rebalance, adding/removing nodes from the panel, the Databases page (create a database with its sharding, replication and ledger settings) and the Security page (roles and grants). **Phase 5 (HA):** Patroni for each group (including the map group with a synchronous replica), metadata synchronized to all nodes, one primary per server (chained placement) and the client router in the agent so that every server accepts reads and writes, manual and automatic failover with safety rules, deadlock detection and restore points. **Phase 6 (ledger):** append-only and updatable ledger tables, the block builder, digest/verify/inclusion proof, the Ledger page. **Phase 7:** client/server signing, anchoring (WORM + OTS/TSA), tile publication and a standalone verifier, a per-shard ledger with an aggregate digest. **Phase 8 (in design since 2026-11-28):** atomic visibility of distributed transactions (no global snapshot, no core patch) and a multi-node ledger (witnesses and a BFT notary; Raft is not used), one release, see the two phase 8 design documents. In every phase, the deliverable must include TAP tests, documentation and a release tag. No sourced time estimate was found for any of these phases (even from the Citus or Yugabyte teams); therefore this document gives no person-month estimates.

### Scope of the first release, and phase 8 (decided 2026-11-15; phase 8 taken up 2026-11-28)

The project owner decided what the first release contains: every phase of this roadmap except phase 8, that is phases 0 to 7, 2b and 9 to 13. Phases 14a, 14b and 14c (export and import of a table and of a database) were added to that list later. All of them are built; the state of every phase is in [../README.md](../README.md). The design of phase 7 (signing, anchoring, tile publication, the aggregate digest and the verifier), written against what of it already exists, is [design/ledger-phase7.md](design/ledger-phase7.md).

**Phase 8, not part of the first release, in design since 2026-11-28:** atomic visibility of distributed transactions across shard groups (**not a global snapshot**: [design/phase8-atomic-visibility.md](design/phase8-atomic-visibility.md); the owner declined core patches on 2026-11-28) and a multi-node ledger with consensus (witnesses and a BFT notary of checkpoints, both in the same release, [design/phase8-multinode-ledger.md](design/phase8-multinode-ledger.md)). The project owner decided on 2026-11-28 to build it; the decisions are the proposed ADRs 0030 to 0034. The research in this document stays as it was written. Until phase 8 is built and switched on, the guarantees are the ones stated for the earlier phases: no global snapshot (a statement that spans shard groups reads each group at its own snapshot), and one ledger chain per shard group with the aggregate digest of phase 7.

### Phases 9 to 12: table lifecycle, elasticity, distributed schemas, real-time analytics (added 2026-11-15)

A comparison with the documentation of Citus 13.0 (2026-11-15) showed what a user of that system would miss here. The project owner asked for every item below to become part of the roadmap, each with its action in the web console. Phases 7 and 8 keep their numbers; the new phases are numbered after them and do not depend on them. Every one of these phases is built under one standing rule ([ADR 0022](adr/0022-the-complete-scan-stays.md)): the distributed scan that moves rows to the originating node and evaluates the statement there stays, in every version, as the path that answers any query shape correctly. Pushdown, repartitioning, sketches and columnar storage are faster paths chosen when their conditions hold; none of them replaces it.

| Phase | What it adds | In the web console | Depends on | Design |
|---|---|---|---|---|
| 2b | Aggregate, sort and limit pushdown; colocated joins; the row router for multi-row `INSERT`, `INSERT ... SELECT` and `COPY FROM` | `EXPLAIN` in the workbench shows the path taken | phase 2a | [design/shard-phase2b.md](design/shard-phase2b.md) |
| 9 (table lifecycle) | Distributing a table that already has rows; turning a distributed or reference table back into an ordinary table; changing the distribution column, the bucket count or the colocation group of a table; partitioned tables as distributed tables | Tables of a database: distribute, undistribute and alter as tasks with progress | phase 4 (bucket movement), phase 2b (row router) | [design/shard-phase9.md](design/shard-phase9.md) |
| 10 (elasticity) | Splitting a bucket; rebalancing in the background with a strategy (by bucket count or by disk size) and a threshold; draining a server | Shards page: split; Rebalance page: strategy, threshold, automatic rebalance on or off, progress and history; Servers page: drain and weight | phase 4, phase 5 (standbys follow a move) | [design/shard-phase10.md](design/shard-phase10.md) |
| 11 (distributed schemas) | Schema-based sharding: every table of a schema lives in one shard group, schemas are placed and moved as units, new schemas can be distributed by default | Database settings: sharding by row or by schema; Schemas list with placement, size and move | phase 4, phase 9 | [design/shard-phase11.md](design/shard-phase11.md) |
| 12 (real-time analytics) | Joins on columns other than the distribution column (repartitioning); `MERGE` on distributed tables; approximate aggregates with pushdown (distinct count, top-n, percentiles); columnar storage; time partitioning with creation ahead of time and retention | Database settings: enable approximate aggregates; Tables: storage format, time partitioning and retention policy | phase 2b | [design/analytics-phase12-queries.md](design/analytics-phase12-queries.md), [design/analytics-phase12-storage.md](design/analytics-phase12-storage.md) |

Versions of `kingres_shard`: 0.4 is the fix round for the reviews of 0.2 and 0.3 (it changed SQL objects of an installed 0.3, so it needed a version of its own). The numbers after it are therefore one higher than the design documents say, which were written before that round: 0.5 is the high-availability part of phase 5 (the designs say 0.4), 0.6 is phase 2b (0.5), 0.7 phase 9 (0.6), 0.8 phase 10 (0.7), 0.9 phase 11 (0.8), and the changes phase 12 needs in it take the next free number. The numbers inside the design documents are not corrected one by one; this paragraph is the reference. Phase 12 adds three extensions: `kingres_sketch` (approximate aggregates, written from the published algorithms), `kingres_columnar` (a table access method written in this repository) and `kingres_timepart` (partition policies). No existing columnar or top-n implementation is bundled: the ones examined are AGPL, derived from AGPL code, or not table storage; the comparison with licences is in the storage design. None of the five designs needs a patch of the PostgreSQL core beyond `subdir` lines in `contrib/meson.build`. The revision numbers of the REST contract that the designs mention are placeholders; each set of additive changes gets its number when it is merged.

Points the designs leave to be settled when each phase is implemented, because they cross phase boundaries:

- After a split (phase 10) a bucket has its own modulus. Every place that computes a bucket as `hash % bucket_count`, in the code and in the phase 2b design, has to use the catalog lookup instead; a missed place gives a wrong answer without an error.
- `colocation.placement_epoch`, a counter, replaces the comparison of placement hashes of version 0.3 in every phase (it also closes review finding S4-01).
- `CREATE TABLE ... (LIKE ... INCLUDING ALL)` does not carry the access method. Bucket moves, the rebuild of phase 9 and the split of phase 10 create their copies that way and must set the access method of each leaf explicitly once columnar tables exist.
- A columnar table is moved with logical decoding of inserts (`kingres_columnar` 0.2) and is not split; a ledger table cannot be columnar; a distributed schema that holds a ledger table is pinned and cannot be moved or drained.
- The phase 2b design needs four corrections before it is implemented: the placement check (epoch instead of a map version in the fragment), `ON CONFLICT DO UPDATE` in a colocated `INSERT ... SELECT` that is shipped whole, an allow-list of extensions whose functions and aggregates may be shipped, and an explicit destination for the batch sender of the row router.
- Time partition policies run as tasks of the manager leader in `kingresd`; its scheduler runs each policy at its interval.

### Phase 13: configuration from the console (added 2026-11-15)

Requested by the project owner: the settings of PostgreSQL on the servers of a cluster, and the time zone the databases work in, are managed from the web console instead of by editing files on each server.

| Part | What it adds | In the web console |
|---|---|---|
| PostgreSQL parameters | Every parameter that the control plane does not own can be set at three levels: for the whole cluster, for a server group, and for one server. A narrower level overrides a wider one. The change is validated against what PostgreSQL says about the parameter, applied to every server it concerns as a task, and reloaded; a parameter that needs a restart is shown as pending until the instance is restarted | A Configuration page: search and categories, the effective value on every server with the level it comes from, differences between servers, pending restarts, an edit dialog with a preview of what changes where, history and revert |
| Time | The clock and time zone of every server are shown, with the difference between the servers' clocks and an alert when it is too large. The time zone of PostgreSQL (and of its log) is set for the cluster, and a database can have its own | A Time tab on the same page; the dashboard shows servers that wait for a restart, parameters that differ inside a group, and the largest clock difference |

The control plane does not set the system clock of a server: that needs the rights of the operating system's administrator and is the job of time synchronization (NTP or chrony). It measures and reports the difference. The design is [design/config-phase13.md](design/config-phase13.md). This phase depends on phase 3 only and is built independently of the sharding phases.

Not requested and therefore not scheduled: isolating one tenant on a bucket of its own (phase 10's split is the mechanism it would use), row-level security on distributed tables, statistics per tenant, distributed functions. The phases were implemented in the order 2b, 9, 10, 11, 12, after phases 4 and 5 were complete.

### Phases 14 and 15: export and import, and third-party extensions

**Phase 14 (export and import).** 14a exports and imports a table as CSV. 14b exports a whole database as one archive and validates an archive without touching a database. 14c creates a new database from an archive. All three are built and are part of the first release; the transfers are staged encrypted files that run as the role that asked ([ADR 0027](adr/0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md)), and the ledger of an imported database starts a new chain ([ADR 0028](adr/0028-ledger-tables-are-carried-as-data-and-restart-their-chain.md)). The design is [design/data-export-import.md](design/data-export-import.md); the operator's view is section 13 of the [operator guide](guide/operator-guide.md#13-export-and-import-of-a-database).

**Phase 15 (management of third-party extensions).** Install and manage extensions that are not part of KingresDB from the console, on every server. It is designed and is not part of the first release: it is merged after 0.1.0, and nothing in this document or in the guide describes it as shipped. Extensions that duplicate a function of KingresDB, such as sharding, are refused.

### Phase 15: extension management (added 2026-11-23, after the first release)

Third-party PostgreSQL extensions (pgvector, PostGIS, pg_cron, pgaudit and the like) on a cluster. It is **not** part of the first release: the scope of 2026-11-15 stays as decided, and the work starts after the first release. The design is [design/extension-management-phase15.md](design/extension-management-phase15.md) and the decision is [ADR 0029](adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md).

| Part | What it adds | In the web console |
|---|---|---|
| Registry and refusals | A reviewed allowlist of extensions the owner approved, bundled with the packages, with a test matrix per extension and major; the no-overlap rule refuses every extension that duplicates a KingresDB component (Citus, TimescaleDB, pg_partman, other columnar and sketch extensions, failover tools); every other extension is refused at `CREATE EXTENSION` with SQLSTATE class `KE` | Extensions page: catalogue with status and reason |
| Cluster-wide install | Install, upgrade and removal on every node in one transaction, version agreement, `add_node` and standbys, restore point before an upgrade | Database page: Extensions tab, tasks with a step per server |
| Preload allowlist | An ordered cluster-wide list of libraries, checked on every server with a scratch start, restarted standbys first | Extensions page: Preload tab |
| Pushdown | Curated function lists for pgvector (with top-k merge) and PostGIS, proved equal to the complete scan | Workbench shows the extensions of a shipped fragment |
| Packaging | Curated extension packages built against KingresDB's `pg_config` for both majors, and a documented way to build others | Package status per server |

Depends on the first release (phases 0 to 7, 2b and 9 to 14) and on the version handshake and restore points of phase 5.

### Phase 16: build options of the released packages and extension packages (added 2026-11-29)

Requested by the project owner after an outside objection that an enterprise customer cannot be sure every PostgreSQL extension and tool works unchanged. The core is not the cause: no file under `src/` is changed (the register in [dev/core-patches.md](dev/core-patches.md) has four entries). Two causes come from packaging, and this phase is about those two only: the options the released packages are built with, and the extensions that are not packaged. It is **designed, not built** (2026-11-29): the owner decided D1 to D3 the same day and the design is [design/build-options-phase16.md](design/build-options-phase16.md). The decisions are recorded in [ADR 0041](adr/0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md), [ADR 0042](adr/0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md) and [ADR 0043](adr/0043-the-authentication-libraries-become-hard-dependencies-after-their-size-and-dependencies-are-measured.md); what the design adds beyond them is **Proposed** ([ADR 0044](adr/0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md), [ADR 0045](adr/0045-every-server-of-a-cluster-has-the-same-package-set-and-a-difference-is-an-alert.md)). Nothing of it is built. The text below is the original statement of the phase; where it says "recommendation" for D1 to D3 the owner has decided as recommended. Figures for size and dependencies are **[Needs verification]** until a build measures them (the plan is section 6 of the design).

Out of scope, on purpose: the rules of distributed tables (they are properties of sharding, listed in [guide/limitations.md](guide/limitations.md) and the `kingres_shard` README) and backup tooling.

**Part A: build options.** [packaging/build/build.sh](../packaging/build/build.sh) builds with `-Dllvm=disabled` ("no JIT: avoids a large LLVM runtime dependency") and with GSSAPI, LDAP, PAM, NLS, PL/Perl, PL/Python and PL/Tcl disabled ("not part of the first release; each adds a run-time dependency and an attack surface that is not needed yet"). SELinux, libcurl and libxslt are disabled the same way. The reason is the same for all: a dependency and an attack surface. The phase answers that reason for each option, so that "off" stays the answer only where it is still the right one.

| Option | Why it is off today | What switching it on costs | Where it would live | What verifies it | Order |
|---|---|---|---|---|---|
| GSSAPI (Kerberos), LDAP, PAM | An authentication library each, linked into the server and into libpq | A run-time dependency on the library of the system (`libkrb5`/`libgssapi`, `libldap`, `libpam`), per target on the RPM side; new methods in `pg_hba.conf`. Size not measured | **[Recommendation]** the main package, after the dependencies are measured, because authentication cannot be a separate package of the same server binary | A test per method against a throwaway server (a KDC, an LDAP server, a PAM stack) that logs in with it, and a build check that the option is on; the test fails on the present packages | 1 |
| PL/Python, PL/Perl | An interpreter and its libraries become a dependency; the languages are untrusted (`plpython3u`, `plperlu`), so they widen what a superuser can reach | The interpreter packages of each target; a functions language that `kingres_shard` does not ship to the groups (a function of a user is never shipped) | **[Recommendation]** one optional package per language for the same version, as PostGIS is planned in its own package (phase 15) | `CREATE EXTENSION plpython3u` and a call in a regression test; a test that the main package has no interpreter dependency | 2 |
| JIT (LLVM) | "A large LLVM runtime dependency" | The LLVM libraries of the target and the `llvmjit` module; the version of LLVM is tied to the build | **[Recommendation]** an optional package that holds the `llvmjit` module and the bitcode files only; the main package stays without it | A test that `jit_above_cost = 0` compiles an expression and the plan says `JIT: Functions`, and that the server runs without the package | 3 |
| PL/Tcl, NLS | PL/Tcl has the smallest demand; NLS adds message catalogs for every program | Tcl runtime; the catalogs, in the package size | **[Recommendation]** last, and only if the owner wants them | The same style of tests: `CREATE EXTENSION pltcl`; a server message in a non-English locale | 4 |
| SELinux, libcurl, libxslt | Same reason | `-Dselinux` builds `contrib/sepgsql`, `-Dlibcurl` the OAuth client of libpq, `-Dlibxslt` the XSLT function of `xml2`; the RPM README says no policy module is needed for the package as it is | Not scheduled | Not scheduled | Open decision D5 |

**Part B: what phase 15 leaves open.** Phase 15 is merged into `kingres-18` (checked at 56bd580015): the registry and its generator, the cluster-wide install, the preload allowlist, the console and the extension packaging (`kingres/packaging/extensions`: the recipes, the ABI guard, the digests per platform); pgvector, pg_cron and pgaudit ship in the Debian package and the image, and the RPM packages do not carry them yet. Pushdown and PostGIS are not merged. Its design already contains a curated set of packaged extensions on both majors (pgvector, pg_cron, pgaudit first) and a documented way to build any other allowlisted extension against the `pg_config` of KingresDB (its goal 6 and the escape hatch). This phase does not repeat them. It covers two things the design does not:

1. **Extension packages for the RPM targets.** The registry has one digest set per platform and major, and a target without a set builds no extensions and `kingresd` refuses to switch them on there ([packaging/rpm/README.md](../packaging/rpm/README.md); the hook is in `make-rpm.sh`; `dev/building-extensions.md`, "One set of digests per platform"). Done on the branch `rpm-ext`: el9, el10, fc44 and fc45 have their sets for both majors and the RPMs carry pgvector, pg_cron and pgaudit; verified by `test-rpm.sh` on each target (the extension created in a database through the API), el9 and fc45 PostgreSQL 19 on the merged tree and the others one merge earlier. Open: the dnf packages of the builders are not pinned (a dated mirror snapshot or exact versions for the compiler packages is owed work, see `dev/releases.md`).
2. **A `kingres-dev` package.** `build.sh` removes headers, `pkgconfig`, the PGXS kit and `ecpg` from the runtime package, and no package carries them ([guide/limitations.md](guide/limitations.md)). The phase 15 text says a `kingres-dev` package is "a later step" and today means building KingresDB from source. This phase makes it a package for the Debian and RPM targets with `pg_config`, the headers and `pgxs.mk`, and a test that builds a small extension against it with `make PG_CONFIG=... && make install` and loads it. Whether it is one package per major is part of D2.

Decisions (D1 to D3 decided by the project owner on 2026-11-29; D4 to D6 keep their recommendations until the owner says otherwise):

| Id | Decision | Status | Record |
|---|---|---|---|
| D1 | Which options are switched on at all | **Decided:** GSSAPI, LDAP, PAM, PL/Python, PL/Perl, JIT; PL/Tcl and NLS only on request (not built now) | [ADR 0041](adr/0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md) |
| D2 | One package or several | **Decided:** several. Authentication (GSSAPI, LDAP, PAM) in the main package; each language and JIT as an optional package of the same version; `kingres-dev` separate | [ADR 0042](adr/0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md) |
| D3 | Whether the authentication libraries become hard dependencies of the main package | **Decided:** yes, after their size and the dependency lists are measured on the deb and the four RPM targets; an unusual figure goes back to the owner | [ADR 0043](adr/0043-the-authentication-libraries-become-hard-dependencies-after-their-size-and-dependencies-are-measured.md) |
| D4 | Whether the untrusted languages are allowed in a cluster managed from the console | Recommendation kept (the code gave no reason to ask again): allowed only when the package is installed, and listed in the audit of the console; designed with the extension registry of phase 15 in section 4.4 of the design | [ADR 0044](adr/0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md) (Proposed) |
| D5 | Whether SELinux, libcurl and libxslt are in this phase | Recommendation kept: no, until a customer needs `sepgsql`, OAuth or XSLT | - |
| D6 | The release in which it ships | Recommendation kept: after phase 15, since the optional packages use its registry (the registry is merged) | - |

The design ([design/build-options-phase16.md](design/build-options-phase16.md)) covers each option (meson option, build and run-time dependencies, what it changes, what the control plane must do), the package split, the measurement plan and the rule for "unusual", the effects on the release script, the upgrade and phase 19's helper, the tests, the security review points, the increments with relative sizes, and eight open questions for the owner with recommended defaults. The first increment is the measurement; every increment that needs a Docker build waits until the 0.2.0 release gate is over.

### Phase 17: benchmarking, chaos testing and performance (added 2026-11-29)

Requested by the project owner after outside critiques that a sharded product has to show real benchmarks, and that a failover mechanism written for this project has to be proven under faults and not only by unit tests. **Schedule: after release 0.3.0.** The repository defines no content for 0.2.0 or 0.3.0 (the changelog has `[Unreleased]`, 0.1.1 and 0.1.0; [dev/releases.md](dev/releases.md) says how a release is made, not what it contains), so the schedule is stated as "after release 0.3.0" and the content of that release is a question for the owner. The phase is planned. It is not designed in detail, nothing of it is built, and it decides nothing yet: every choice below is a **[Recommendation]** until the owner decides it. Nothing in it changes ADR 0021 (failover in `kingresd`, no Patroni shipped) or ADR 0022 (the complete scan stays).

What exists today. There is no cluster benchmark. The only performance script is [contrib/kingres_columnar/perf/perf.sh](../../contrib/kingres_columnar/perf/perf.sh) (columnar storage against heap). The cluster tests in `kingres/control-plane/internal/clustertest` and the TAP tests of `kingres_shard` compare the answers of a cluster with those of a single node and inject faults at named points, so they show correctness and not throughput or latency. `pgbench` is in the tree (`src/bin/pgbench`) and is used by TAP tests of `kingres_columnar`; whether the packages ship it was not checked. The phase has three parts that share one cluster rig: benchmarking, performance improvement and chaos testing.

**Part 1: benchmarking.**

1. **A harness in the repository.** **[Recommendation]** `kingres/bench/` (a directory under `kingres/`, as [dev/repository-layout.md](dev/repository-layout.md) requires: no new directory in the repository root; the layout file is updated when the directory is created). It builds the systems under test, loads data, runs a workload, and writes the raw results plus the exact configuration (versions, commit, settings, hardware description, seed), so that somebody else can repeat the run.
2. **Systems under test**, on the same hardware, the same PostgreSQL major and the same durability settings.

| Id | System | Why it is in |
|---|---|---|
| S1 | One plain PostgreSQL server | The floor: what one server does with no layer on top |
| S2 | A plain PostgreSQL cluster with Patroni: one primary and standbys, synchronous and asynchronous | The baseline of the objection. Patroni and its store are installed in the benchmark rig only |
| S3 | One KingresDB server | The cost of routing, the extensions and two-phase commit with no scale-out |
| S4 | A KingresDB cluster of three or more servers | Scale-out, rebalance and failover |

What the comparison with Patroni can and cannot show. Patroni does not shard. S2 is therefore the baseline for workloads that fit one primary (what do the routing and the two-phase commit of KingresDB cost there?) and for availability (time to fail over, what is lost). For workloads that outgrow one primary it is the line that answers "does scaling out pay?", and it cannot show a sharded result of its own. It says nothing about the ledger, which plain PostgreSQL does not have.

3. **Workloads**, each with what it measures. The wording is "in the shape of TPC-C" and "in the shape of TPC-H"; no result is claimed as a TPC result.

| Id | Workload | What it measures |
|---|---|---|
| W1 | Single-key reads and writes | The overhead of routing |
| W2 | A multi-table transactional workload in the shape of TPC-C, with colocated tables and reference tables | A realistic transactional mix; the share of transactions that stay in one group |
| W3 | Transactions that write in several groups | The cost of two-phase commit |
| W4 | Joins in each path of `kingres_shard` (the names are those of its README: colocated join, join with a reference table, repartitioned join routed and broadcast, the complete scan) | What each path costs and where the planner changes path |
| W5 | Aggregation, ordering and limit over all groups (a subset in the shape of TPC-H) | Partial aggregation, sorted streams, the complete scan |
| W6 | Bulk load: `COPY` and multi-row `INSERT` | The row router |
| W7 | A workload while a rebalance runs, and the measurements of moves listed under task 3a | The cost of a bucket move to the foreground load |
| W8 | A workload through a failover | Time to recover and what is lost, on S2 and on S4 |
| W9 | Scaling from one server to N | Whether throughput grows with servers, and where it stops |

3a. **Measurements of moves (W7), explicit.** What exists: the shard phase 4 design records that `t/027_move_under_load.pl` (three writers on three nodes, four moves under load, out of tree, one machine, `cassert` build) saw a move take about 0.2 s, about 1.6 s when one switch attempt met a lock cycle, and the longest statement 1.0 s at the default lock timeout ([design/shard-phase4.md](design/shard-phase4.md), "Other deviations"). That is a test run and not a benchmark. No measurement of the WAL a move generates or retains, of the disk it uses, or of its effect on throughput was found. W7 measures, for one move and for a whole rebalance run, at several bucket sizes and several write rates, each with the configuration it ran under:
   - the duration of each phase of a move (preparing, copying, catching up, switching, cleaning);
   - the WAL generated, the WAL retained by the logical slot on the source, and the peak disk use on the source and on the target;
   - the time writers wait at the switch, as a distribution, and how often a switch attempt is abandoned;
   - the effect on throughput and on latency percentiles of the foreground workload during the copy, the catch-up and the switch;
   - the same with several moves at once (the extension allows moves of different buckets together; the control plane runs one move at a time, so this is first a measurement of the extension);
   - the cost of a move that is cancelled or fails and is undone.

3b. **Analytics (W5 and W6 extended): a measured use for each feature of phase 12.** Phase 12 added three extensions (`kingres_columnar`, `kingres_sketch`, `kingres_timepart`). No recorded measurement of any of them was found: `contrib/kingres_columnar/perf/perf.sh` (with `shapes.sql`) measures size on disk and scan time against heap on four data shapes on a throwaway server, asserts nothing, runs on an idle server with no concurrent writes, and no result of a run is in the work log, the reviews, the designs or the changelog. Tasks:
   - **A hybrid workload on a time-partitioned table.** Writes at a fixed rate into the recent partitions while analytic queries (aggregation with grouping over a time range, a few columns of a wide table, a selective filter) run on the old partitions. The same run with the old partitions in row storage and in columnar storage. Reported: the write throughput and latency percentiles with and without the analytic load, and the analytic query times with and without the write load, on one server and on a cluster.
   - **Columnar against row storage in isolation**, as `perf.sh` does, with the results recorded: size on disk per codec, scan time for narrow and wide projections, for selective and unselective filters, with a cold and a warm cache, serial and parallel (the script reads the columnar table serially only; the parallel scan of the README is not measured by it). The cases where columnar is expected to lose (a point lookup by key, a read of all columns, small tables) are measured and stated. There is no vectorised execution, so the expected gain is in reading less and not in computing faster, and for data already in memory it may be small; that is a hypothesis until measured.
   - **The cost of the conversion** of a partition to columnar storage: time, WAL, the time writers of the partition wait, and the disk used during the copy.
   - **`kingres_sketch`:** the accuracy and the speed of its aggregates against the exact ones, on one server and pushed to the shard groups. **`kingres_timepart`:** the cost of a policy run.
   - **A rule for the result.** Where the measurement shows no gain for a stated use, the documents say so. A feature keeps its place by a measured use; that is the answer to "the product has every feature". **Open decision B5** for the owner: what happens to a feature that has no measured use (**[Recommendation]** it stays, is marked "not shown to help" in its README and the guide, and is reviewed after each release; removal is the owner's decision).

4. **What is reported for each run:** throughput, latency percentiles, for W8 the time to recover and what was lost, the raw files, the configuration, and the limits of the run (what the run does not show).
5. **Publication.** Results live in the repository under `kingres/bench/results/` (one directory per run) and on the wiki. A number is published only with its configuration and method; a number without them is not published.

**Part 2: performance improvement**, driven by part 1.

1. Profile the slowest results. Record each finding with its measurement, fix, and measure again with the same run.
2. Candidate areas, taken from what the documents already say is slow and marked as **candidates until measured:** the complete scan that moves rows ([ADR 0022](adr/0022-the-complete-scan-stays.md), [guide/limitations.md](guide/limitations.md)); statements that are not pushed down; the limits of the repartitioned join (two moved tables at once, a broadcast table of which no column is needed, the 64 MB default of `kingres_shard.repartition_max_bytes`: the README of `kingres_shard`, "The repartitioned join").
3. **The complete scan stays as the fallback of every query.** An improvement only adds a faster path.
4. **Regression rule.** A subset of the benchmarks is rerun before a release and compared with the last release; a result that is worse beyond a stated bound is a finding.

**Part 3: chaos testing.** Chaos testing sits in this phase because it needs the same cluster rig. The failover, the leases and the fencing of `kingresd` are new code written for this project (ADR 0021 names that as the main cost), and the critique is that a failure of one server must be shown to leave the ledger, the replication, the shard ownership, the pending transactions and the sequences consistent.

What exists. Deterministic cluster tests inject faults at chosen moments: 92 files in `clustertest`, 26 of them by file name on failover, leases, fencing, standbys and faults; 22 of the 247 TAP tests of `kingres_shard` are on standbys, promotion, failover and switchover. The fault hook of `kingresd` ([internal/fault](../control-plane/internal/fault/fault.go)) blocks calls between servers in both directions (`Isolate`), steps the clock (`ClockOffsetMs`), delays named steps, and stops a process (`Pause`, SIGSTOP). `Isolate` cuts the calls of `kingresd` to other servers and from them (in `peerclient` and `internalapi`); from the code, it does not cut PostgreSQL replication or client connections, which is not tested as a network fault. What is missing: random and combined fault schedules over long runs, a recorded client history with a checker, faults at the network level (delay, loss, one link, an asymmetric cut), two failures at once, and a failure during a whole rebalance (a failover, a switchover and a map group failover during one bucket move are tested: `rebalance_failover_test.go`, `t/054_failover_move.pl`).

1. **One harness, not two.** The design of phase 8 ([phase8-atomic-visibility.md](design/phase8-atomic-visibility.md), section 9.1) plans a Jepsen-style harness, P8-T, on the cluster tests, with nemeses and a checker. This part builds the general cluster harness; the atomic-visibility checks of phase 8 run on it. If P8-T is built first, this part extends it and does not start another. Placement follows the phase 8 design: next to the cluster tests.
2. **Nemeses.** "Exists" means a deterministic test exists today.

| Nemesis | State |
|---|---|
| Kill and restart of a PostgreSQL instance and of `kingresd` | Exists (failover, watchdog and ledger tests); new: random timing |
| A server powered off | New (a kill of the instance and of `kingresd` exists) |
| Network partition: majority side and minority side, the map group cut off, one link | Exists at the level of `kingresd` calls (`Isolate`; `lease_test.go`, `failover_f3_test.go`); new at the network level, with PostgreSQL replication and client connections cut too |
| Delay and packet loss | New in general (delays of named steps exist) |
| A full disk | New (none found) |
| A stepped clock; a suspended process | Exist (`TestWallClockStepChangesNothingForLeases`, `liveness_test.go`, `TestPausedKingresdNeverActsOnALeaseItLost`, `fencing_stall_test.go`); new: a suspended machine |
| Two failures at once | New (guide/limitations.md says it is not tested) |
| A failure during a bucket move | Exists (`rebalance_failover_test.go`, `t/054`); new: during a whole rebalance |
| The target dies, the source dies, the map group primary dies, or the network is cut, at each of the five phases of a move (preparing, copying, catching up, switching, cleaning) | Partly: the target or the source lost, and a failover, a switchover or a map group failover, during a move (`rebalance_faults_test.go`, `rebalance_failover_test.go`, `t/028_move_faults.pl`, `t/054_failover_move.pl`); new: every combination of fault and phase, and the cut network |
| A failure during a map group switchover | Partly (the map group failover tests); new: random timing |
| A failure during an export or an import | New (the failover of the manager leader during a transfer is not tested, CHANGELOG, known limitations) |

3. **Checks during and after every run**, one per question of the critique.

| Id | Question | Check |
|---|---|---|
| C1 | Shard ownership | One primary per group at any moment; the bucket map and the catalog term agree on every server |
| C2 | Pending transactions | Every two-phase transaction ends committed on all participants or on none; a half-committed one with an asynchronous standby is reported, as the README of `kingres_shard` says |
| C3 | Replication | No acknowledged write is lost with a synchronous standby; the loss with an asynchronous one is what the dry run of the failover announced |
| C4 | Ledger | The chain of every group verifies against the digests exported before the fault; a chain shorter than what was published stops the publication with the alert `ledgerChainDiverged` |
| C5 | Sequences | No duplicate value after a failover. The repository does not document what a sequence does across a failover (it says only that sequences are node-local and that values after a restore point are handed out again), so this task is to define the behaviour and then test it |

4. **A recorded history of client operations and a checker.** The limit is stated: until phase 8 there is no global snapshot ([ADR 0009](adr/0009-two-phase-commit-no-global-snapshot.md)), so the checker checks the guarantees KingresDB makes, not serializability across groups.
5. **Runs are long and random.** They are recorded runs, with their seed, schedule and result in the work log, and are not part of the local suite. Every failure found becomes a deterministic test with a named fault point in the existing suites.

**Open decisions for the owner** (each with a recommendation).

| Id | Decision | Recommendation |
|---|---|---|
| B1 | The hardware. A developer machine under WSL2 gives no publishable numbers, and the project runs no build service by decision | Rent or borrow identical machines for the length of the runs, publish their description with the numbers |
| B2 | The tools. `pgbench` is in the tree. HammerDB, sysbench and BenchBase need a licence check and the owner's approval | `pgbench` with own scripts first; another tool only after the licence is checked |
| B3 | Whether Citus is also a system under test. The owner named Patroni and KingresDB only | Decide it explicitly; recommend yes for W2 to W5 as the sharded comparison, with the licence of Citus checked first |
| B4 | The scale of the data | One size that fits memory and one that does not |
| B5 | What happens to a feature without a measured use | See task 3b |
| C-a | The chaos tool: an own harness in Go next to the cluster tests, or Jepsen (Clojure; needs a licence check and approval) | An own harness in Go, because the fault hook and the cluster tests are Go |
| C-b | The rig for chaos runs | The same as B1 |
| C-c | Whether S2 (PostgreSQL with Patroni) runs through the same nemeses | Yes; the rig has it anyway |
| C-d | The exit criterion: what must pass before automatic failover is recommended as on by default | A named number of long runs with the full nemesis list and zero violations of C1 to C5, and the repeated runs of the switchover tests at 100 of 100 on both majors |

### Phase 18: ledger trust anchors completed (added 2026-11-29)

Requested by the project owner after the critique that "tamper-evident is not tamper-proof": the root of trust must be outside the control of the database. The project agrees ([contrib/kingres_ledger/README.md](../../contrib/kingres_ledger/README.md): the digest kept outside the database is the root of trust and the ledger does not prevent a change), and phase 7 built signing, publication and anchoring. Four gaps remain. This section gives each one a single home. Planned; not scheduled; nothing of it is built.

| Gap | Where it is tracked |
|---|---|
| 1. Anchoring to RFC 3161 authorities and to OpenTimestamps was tested against local fakes only | **Here**, task 2 |
| 2. The check `anchors` inside `startLedgerVerification` and the scheduled audit of the publication are not built | **Here**, task 1. The design of phase 7 lists them in step 20 (`checks` of `startLedgerVerification`, "publication audit and anchor checks", and the `publication` audit job); the server answers 422 `unsupported_operation` for both. The status row of phase 7 in `README.md` said "done, except step 24", which was not exact for them, and is corrected |
| 3. An external signer command is not built, so the signing key is on the server | **Not copied.** Phase 7, step 24 (external signer `command`, publication mirrors, `ledger/anchor/probe`), an optional step of [design/ledger-phase7.md](design/ledger-phase7.md) |
| 4. A third-party witness | **Not copied.** Phase 8, in design: [design/phase8-multinode-ledger.md](design/phase8-multinode-ledger.md) and [ADR 0033](adr/0033-multi-node-ledger-witnesses-then-a-bft-notary-of-checkpoints.md) (witnesses, then a notary of checkpoints) |

Tasks.

1. Build the check `anchors` of `startLedgerVerification` and the scheduled audit of the publication (step 20 of the phase 7 design). The standalone verifier already checks anchors offline; this task is the server side and the console. Verified by the cluster tests of the ledger with a published log that is altered, and by the check answering with evidence instead of `unsupported_operation`.
2. Runs against real authorities: an RFC 3161 time-stamp authority and the OpenTimestamps calendars. A run needs network access and possibly an account, so it is a manual, recorded run (the date, the authority, the evidence files, the verifier's result) in the work log, and not part of a local suite. The local fakes stay as the suite.

Open decisions: **L1**, which authorities (**[Recommendation]** one RFC 3161 authority run by a third party that publishes its terms of use, and the public OpenTimestamps calendars, whose list the design says must be confirmed at build time); **L2**, the release in which task 1 ships (**[Recommendation]** the next release, because it is small and closes a statement the documents have to qualify).

### Phase 19: upgrade of a cluster from the console (added 2026-11-29)

Requested by the project owner: the console upgrades the KingresDB cluster and its servers from a package. **Schedule: ships with release 0.3.0, built in parallel with other work.** The repository does not define the content of 0.3.0 (see phase 17); this phase is the first item assigned to it. The phase is planned. It is not designed in detail and nothing of it is built. The decisions below were taken by the project owner on 2026-11-29 and are recorded in [ADR 0035](adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md), [ADR 0036](adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md) and [ADR 0037](adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md). What is marked **[Recommendation]** is not decided.

Today an upgrade is a manual procedure, described in [guide/upgrade.md](guide/upgrade.md). The guide states what is painful: there is no move between PostgreSQL majors; there is no downgrade and no rollback of a package upgrade or of `ALTER EXTENSION ... UPDATE`; the extensions are updated by hand in each database on every server (only the ledger has a console task, `ledger.upgrade`); from the restart of the first server with the new library until every server has run the update, distributed scans and fan-out writes fail while single-key reads and writes keep working, and the settings `kingres_shard.enable_pushdown`, `enable_bulk_routing` and `enable_copy_routing` have to be switched off by hand; a package upgrade restarts the service and the database of that server, and no planned switchover and no restore of preferred primaries may run while servers of two versions run (the alert `versionMismatch`). The package upgrade was tested only for a revision bump of the same version, and the order for a whole cluster is "a recommendation and not a tested procedure". What is good: one `ALTER EXTENSION kingres_shard UPDATE` takes any earlier version to the current one and a regression test compares the result with a fresh install; `kingresd` migrates the system database itself; the REST contract is additive; tasks survive the restart.

The phase reuses what exists and adds no second mechanism: durable tasks with steps and fencing (the task engine of the control plane), the staging of files between servers under the internal mutual-TLS API ([ADR 0027](adr/0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md)), the push of settings of phase 13 ([design/config-phase13.md](design/config-phase13.md)), the task `ledger.upgrade`, the alert `versionMismatch` and the signed `kingres-SHA256SUMS` of the releases.

Scope: upgrades between KingresDB versions on the same PostgreSQL major, including a new PostgreSQL minor that the package carries. A move between PostgreSQL majors is not in this phase; it stays undesigned ([ADR 0023](adr/0023-one-extension-source-for-several-majors.md), [guide/upgrade.md](guide/upgrade.md)). A deployment from the container image is upgraded by replacing the image, which the console cannot do. The image is on Docker Hub (`kingres/kingres`) and not on the GitHub releases; for such a server the console reports the installed version and says that the image has to be replaced.

**Decided (2026-11-29, by the project owner).**

| Id | Decision | Where |
|---|---|---|
| U1 | The source of a package is the GitHub releases of the project (`KingresDB/Kingres`), not an upload | [ADR 0035](adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md) |
| U2 | A small root-owned helper, started by a systemd unit, installs only a package whose checksum is in a sums file signed by a trusted release key, and accepts nothing else; an ADR comes before any code and an independent review before release | [ADR 0036](adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md) |
| U3 | The pause of writes is measured and documented first; a planned switchover between two versions is decided only after a test shows it safe | tasks 8 and 9 |
| U4 | The stop state is defined and tested first; no rollback is promised in 0.3.0 | task 12 |
| U5 | An upgrade starts only when an administrator starts it. The cluster may check GitHub, show that a newer release exists, and fetch and verify it, and installs nothing by itself | ADR 0035 |
| U6 | A cluster without outbound access is upgraded by upload of the same signed files, with the same verification, preflight and run | ADR 0035 |
| U7 | Rotation of the release key in the standard way, with a key added by an administrator | [ADR 0037](adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) |
| U8 | A release key that is **not** endorsed by a key the cluster already trusts does not take effect from the console alone. It needs a local step run as root on each server, and the console says so. An endorsed key is added by an administrator from the console, by REST or with `kingres-cli` and takes effect through the helper without a local step. Why: otherwise an administrator session would be equivalent to root on every server | ADR 0037 |

Tasks.

1. **The source.** The check for a new version, the fetch, and the release to fetch:
   - **What is fetched.** The release of the cluster's own PostgreSQL major (`kingres-<version>-pg18` or `-pg19`; the tags are listed in [dev/releases.md](dev/releases.md)); from it the asset of each server's platform (the cluster may hold Debian and RPM servers: `kingres_<version>+pgNN-<revision>_amd64.deb`, `kingres-pgNN-<version>-<revision>.<target>.x86_64.rpm` for `el9`, `el10`, `fc44` and `fc45`), `kingres-SHA256SUMS` and `kingres-SHA256SUMS.note`.
   - **Who fetches.** **[Recommendation, to be confirmed in the design]** the manager leader fetches once and distributes over the internal API (task 3), so that one server needs an outbound connection and every server still verifies independently. The alternative, every server fetches, is not recommended: every server needs outbound access, the cluster asks GitHub several times, and the servers could end with different files.
   - **What is offered.** Only a published, non-pre-release version newer than the installed one.
   - **The check.** The console shows that a newer release exists. How often GitHub is asked is a setting, and the check and the fetch can be switched off. An unauthenticated request to the GitHub API is rate limited, and a request shows the address of the cluster to GitHub; both are stated in the guide.
   - **Rule of the phase.** Nothing is installed without an administrator starting it (U5).
   - **Outbound access.** HTTPS from the fetching server to GitHub, with proxy settings. A cluster that cannot reach GitHub uses the upload (U6): the administrator uploads the package for each platform in the cluster, the sums file and its note, in the console, by REST or with `kingres-cli`.
2. **Verification before anything is installed.** The signed note of `kingres-SHA256SUMS` is verified with a release key that the installed product trusts, and then the checksum of each file against the sums file. The key that verifies is never fetched from GitHub; GitHub is a transport that is not trusted. A release whose note does not verify with a trusted key is refused. Every server verifies independently and not only the leader. A package of another PostgreSQL major, of another platform, or older than the installed one is refused with the reason. The release signs the sums file, not each package (from 0.1.1 on; the sums of 0.1.0 are unsigned).
3. **Distribution** of the verified files to every server over the internal API, staged and checked again on arrival (the mechanism of ADR 0027).
4. **The release keys (U7).** **Design to be confirmed in the review**; the owner's words, "standard practice" and "added by an administrator", are fixed. The release key of the verifier (Ed25519, `kingres-verify-release`) signs the sums note; its public key is published in [verifier/README.md](../verifier/README.md) ("The release key") and in the wiki page "The Verifier", and **is not shipped in the installed product today** (the package ships the verifier binary only). The phase ships it, in a root-owned file, as the first key of a set. The cluster trusts a set of keys: those the package ships plus those an administrator added. A release is accepted when its sums note carries a valid signature of a key of the set that is not retired.
   - **Ordinary rotation needs no action.** A release signed with the current key ships the next key, so a cluster that installs it trusts the next key afterwards. For an overlap period releases are signed with both keys. How long the overlap is, is an open point of the release process ([dev/releases.md](dev/releases.md)), not of the owner.
   - **Adding a key** (console, REST and `kingres-cli`, `kingres_admin` only): the console shows the fingerprint and the administrator confirms it against the fingerprint the project publishes. Every addition, retirement and removal is in the audit log and is shown on the Upgrade page with who did it and when.
   - **Endorsement.** The project publishes with a new key a statement signed by the current key (a key transition statement). A key with a valid endorsement from a trusted key is shown as endorsed; a key without one (the old key was lost or compromised) is shown as not endorsed, and the administrator is told that the fingerprint is then the only check.
   - **Retirement and compromise.** An administrator can retire a key, after which releases signed only by it are refused. When a key is compromised the project publishes the fact, the new key and its fingerprint in the verifier README and the wiki, and the operator retires the key and adds the new one by the fingerprint.
   - **A key that is not endorsed (U8).** It is recorded by the console as pending and is trusted by no server until the local step has run on that server. The local command (its name is for the design) shows the fingerprint, asks for confirmation, installs the key into the root-owned key set of that server, and writes an audit record that the console shows. While some servers have the key and others do not, the console shows the key per server (pending, trusted) and the Upgrade page does not offer a release that only the pending key signed. A release signed by a key that a server has not accepted is refused by that server.
5. **The privilege boundary (security-critical).** Installing a package needs root, and `kingresd` does not run as root: both unit files (the Debian unit, which the RPM copies) run it as the user `kingres` with `NoNewPrivileges=yes`, an empty `CapabilityBoundingSet` and `AmbientCapabilities`, and `ProtectSystem=strict` ([packaging/deb/kingres.service](../packaging/deb/kingres.service)). The helper of ADR 0036 installs whatever a trusted key signed, so whoever can add a key to the set the helper trusts can install a package as root. If `kingresd` could write that set, a compromised `kingresd` or a stolen administrator session would be root on every server. Therefore **[Recommendation, design to be confirmed in the review]**: the helper reads its key set from a root-owned place; an added key reaches that place only through the helper, which accepts it when it is endorsed by a key already there; a key without an endorsement is installed by a local command run as root on each server, and the console says so (decision U8). The helper exists on both the Debian and the RPM targets, is small enough to review in one sitting, and has its own audit record.
6. **Preflight**, a dry run that the console shows before the administrator confirms: every server reachable and healthy; `check_cluster()` clean; no rebalance, table operation, export, import, failover or switchover unfinished; standbys in sync for the groups that commit synchronously; an upgrade path exists from each installed extension version; enough disk space; a recent backup or a coordinated restore point taken as a step (the administrator confirms that the backup exists and is restorable; the task does not check that).
7. **The run**, one durable task with a step per server that can be paused and resumed and survives a change of the manager leader. The order: servers that hold only standbys first and the manager leader last (today a recommendation; this task makes it a tested procedure). For each server: install the package through the helper, restart, wait until it is healthy and its standbys stream again, then the next. The restart order that exists is kept: the standbys of a group before its primary, for the preload list of `kingres_columnar`.
8. **The pause of writes (U3).** A restart pauses the writes of the groups whose primary the server holds. The pause per group is measured during the run and documented in `guide/upgrade.md`.
9. **A switchover between two versions (U3).** The guide tells the operator not to run one while versions are mixed. It is not used unless a cluster test shows it safe; that test is a task of the phase.
10. **The extensions.** After every server runs the new package the task runs `ALTER EXTENSION ... UPDATE` in every database on every server in the order of the guide, switches the three routing settings off for the mixed window and back on afterwards, runs the ledger upgrade, and ends only when `versionMismatch` is gone and `check_cluster()` is clean.
11. **Failure.** What the task does when a server does not come back, when an update fails on one node, and when the leader changes in the middle.
12. **The stop state, no rollback (U4).** There is no downgrade today. The phase defines what "stop" leaves behind: a mixed cluster that keeps serving single-key reads and writes, with the routing settings off and the alert raised, and what does not work (distributed scans and fan-out writes). The stop state is tested with a fault at every step and documented. The guide says that no rollback is promised in 0.3.0; whether a package downgrade is built is not decided.
13. **Interfaces.** The REST contract first (`kingres/api/openapi.yaml`, additive); a console page, Upgrade (the installed version of every server, the newer release and its verification, the fetched or uploaded files, the key set, the preflight, the progress per server, pause and resume); the same operations in `kingres-cli`, with commands, tests, documentation and packaging, as the project requires for every REST or operator change. Roles: **[Recommendation]** `kingres_admin` may check, fetch, upload, start and manage keys; every action is in the audit log.
14. **Tests.** The tests do not depend on the network: a fake release server stands for GitHub. Package tests of a version-to-version upgrade on the Debian and the RPM targets and on both majors. Cluster tests of the whole run with a fault at every step (a server dies during its own upgrade, the leader changes, a package fails verification on one server, an extension update fails on one node), with a write load running, and a check that nothing acknowledged is lost. Tests of the helper (a file that fails verification, a replayed older package, a file that changed after verification, a request from another user) and of the key set (a rotation through a transition release; an added and endorsed key; an added key without endorsement; a retired key; a release signed by an unknown key; a forged endorsement). A non-endorsed key added in the console is recorded as pending and trusted by no server until the local step ran there, and a release signed by it is refused by a server that has not run the step. One recorded manual run against a real GitHub release before the phase is called done.
15. **Documentation.** `guide/upgrade.md` is rewritten around the console procedure, with the manual procedure kept as the fallback; the release notes; the wiki.

Dependencies. The phase needs nothing from phase 16 or phase 17, which is why it can be built in parallel. It touches the control plane, the packaging and the console, so it must not collide with other work on them: phase 15 (its branches change the control plane, the console and the packaging), phase 16 (packaging) and the REST contract revisions. It probably adds no SQL object (the task runs existing `ALTER EXTENSION` statements and the existing `check_cluster()`); if it needs one, the rule of one line of work at a time on `contrib/kingres_shard` applies and has to be checked first.

### Phase 20: memory warm-up of tables from the console (added 2026-11-29)

Requested by the project owner: an administrator chooses a table in the console and the cluster keeps that table in memory, so that reading it does not wait for the disk; the cluster does this by itself on each of its servers; and the cluster's use of memory is arranged for speed. **Schedule: the whole phase ships with release 0.3.0 (decision M6); it is the second item assigned to that release, after phase 19. The design is written ([design/memory-warmup-phase20.md](design/memory-warmup-phase20.md)) and awaits the owner's review; nothing of it is built.** The decisions below were taken by the project owner on 2026-11-29 and are recorded in [ADR 0047](adr/0047-tables-are-kept-in-memory-by-warming-them-and-the-feature-is-off-until-an-administrator-switches-it-on.md) and [ADR 0048](adr/0048-the-mark-of-a-warm-table-is-a-policy-in-the-system-database-of-the-control-plane.md). What is marked **[Recommendation]** is not decided, and every number in this section is a starting value until the measurements of task 21 confirm or change it.

**What PostgreSQL can do and what it cannot.** PostgreSQL has no in-memory table, and it cannot pin a table in memory: any page in the shared buffers can be evicted when another page needs the buffer. Without a change to PostgreSQL four things are possible, and the phase uses all four: to *warm* a relation (read its pages into the shared buffers, the function `pg_prewarm`); to *keep it warm* (warm it again when pages fell out); to *give it room* (the size of the shared buffers); and to *restore the buffers after a restart* (the automatic prewarm of the library `pg_prewarm`). Reads of a warm table are then answered from memory. **Writes still reach the disk**: every commit writes WAL, and how long a commit waits for it is the durability level of the database (`async`, `sync`, `syncApply`), which exists and which this phase does not change. The documents and the console say "warm", never "pinned" or "in-memory table".

**What exists today (0.2.0).**

- The memory quota of a server sets `shared_buffers` of **each instance of the server** to a quarter of the quota (a standby instance is made from a copy of the settings of the server's own instance, so a server with two instances has two pools of that size; the design of the phase divides them, see the design document, K2), `effective_cache_size` to half and `maintenance_work_mem` to a sixteenth (at most 2 GiB); the ratios are fixed, `work_mem` is not derived, and the formula is written in three places (`instance.MemorySettings`, and the setup and join code of `internal/cluster`). The quota is changed per server (`PATCH /this-server/settings`, a call that is never forwarded to another server) and applies at the restart of the instance.
- `pg_prewarm` and `pg_buffercache` are entries of the extension registry of phase 15, with the placement `perNode`: they act on the node they run on, so today an operator runs them by hand on every node. The entry of `pg_prewarm` has no preload library, so the automatic prewarm cannot be switched on ("the library is not preloaded").
- A hash-distributed table is, on every node, a table partitioned by hash with one partition `<table>_bNNNN` for each bucket that the node's shard group owns (and leaves below it for a user-partitioned table); a reference table is held in full by every node; the tables of a distributed schema hold rows on one shard group and are empty shells elsewhere. The warm set of one table is therefore a different set of relations, of a different size, on every node, and it changes when buckets move.
- `huge_pages` and the other parameters that can stop a server from starting are refused on the Configuration page (P13R-02 of phase 13). A separate WAL directory is in the REST contract and in the setup form and is answered 422 `unsupported`.

**What the phase does not do.** No unlogged table: `kingres_shard` refuses one as a distributed or reference table, `kingres_columnar` has none, it is not replicated to a standby and cannot be moved with its bucket. No tablespace on a memory file system: the PostgreSQL documentation warns that losing a tablespace can make the whole cluster unable to start. No in-memory table access method: it would have to solve WAL, replication, failover and bucket moves again. No core patch ([ADR 0001](adr/0001-thin-fork-with-extensions.md)). `huge_pages` stays refused on the Configuration page.

**Decided (2026-11-29, by the project owner).**

| Id | Decision |
|---|---|
| M1 | The console gets a **Warm-up** section. From it the cluster itself, server by server, compares the size of the chosen tables with the memory of each server, sets the memory quota so that they fit, runs `pg_prewarm` for the tables and their indexes on every server, and shows the result read from `pg_buffercache`. Nothing of this is run by hand on a server |
| M2 | **Automatic prewarm.** The library `pg_prewarm` becomes an allowed preload library, so that a server restores its buffers by itself after a restart |
| M3 | **Warm tables**, in full: a mark on a table chosen in the console that reaches every server; a keeper that warms the table and its indexes on every server after a start, after a promotion and after the arrival of a bucket, and warms again what fell out; a budget that refuses a selection that does not fit; the share of every warm table that is in memory, per server, in the console |
| M4 | **The memory architecture of the cluster**: a memory profile instead of the one fixed ratio, huge pages as a checked step of the setup, and the WAL on a separate device |
| M5 | **The feature must not disturb the use of the system.** It is managed in the console, it is **off** until an administrator switches it on, and once it is on **every part of it is a setting** |
| M6 | **The whole phase ships with release 0.3.0**, all four parts, not in stages |
| M7 | **The mark of a warm table is stored in the control plane** (the system database), not in a catalog of `kingres_shard` ([ADR 0048](adr/0048-the-mark-of-a-warm-table-is-a-policy-in-the-system-database-of-the-control-plane.md)) |
| M8 | **Moving the WAL of an existing server is part of this phase**, as its last task |
| M9 | **The design of the whole phase is written in one document**, all four parts together, before any code |

**Rules of the phase** (they follow from M5; each is a requirement with a test in task 23).

1. **Off means nothing.** While the feature is off the control plane starts no job and no task for it, opens no session for it, runs no statement for it, and changes no setting and no preload list. A cluster upgraded from 0.2.0 behaves exactly as before until an administrator switches the feature on.
2. **Every part has its own switch**: the manual warm-up, the automatic prewarm, the warm tables with their keeper, the memory advice, the profile. Switching the feature or a part off stops its running work at the next chunk and stops its job; it restarts nothing and removes nothing. Taking the library off the preload list and changing a quota back are separate actions of the administrator.
3. **Nothing restarts by itself.** A change of the quota, of the profile, of the preload list or of the WAL directory needs a restart. The feature computes and writes the values; the restart is started by an administrator through the tasks that exist (`config.restart`, the restart of a preload change, the restart of an instance), with `acknowledgeDowntime` and their order of standbys and primaries.
4. **Warming only reads.** It reads pages into the shared buffers. It writes no row, changes no statistic that the planner uses, changes no plan and no result of a query.
5. **It never waits in front of another statement.** `pg_prewarm` takes the lock `ACCESS SHARE` on one relation for the length of one call. A long call would make an `ALTER TABLE` wait, and every later statement would wait behind that one. So a relation is warmed in chunks of blocks (the arguments `first_block` and `last_block`), each chunk is one short statement under a `lock_timeout`, and a relation whose lock is not granted at once is skipped and tried again later.
6. **It gives way.** One relation at a time on an instance, with a limit on the megabytes read per second. Warming of a table stops at the next chunk while a bucket move, a rebalance, a table change, an export or an import works on that table, while a failover or a switchover of its group is unfinished, and while the standbys of its group lag by more than a set number of bytes. A warm-up task has a subject of its own, so it never makes an operation of an administrator wait or be refused ("at most one unfinished task per subject").
7. **A budget.** The warm relations of an instance may take at most a set share of its shared buffers. A selection that does not fit is refused with the figures of every server. When the warm set of a node grows later (rows, a bucket that arrived) and passes the budget, the keeper warms by the order of priority up to the budget, shows the rest as "over budget" and raises an alert. It never evicts anything on purpose.
8. **A failure stays inside the feature.** A warm-up that fails on one instance is a failed step and an alert; it changes nothing for the sessions of users, and the keeper waits longer before each new attempt.
9. **Honest figures.** The console shows the measured share of each table that is in the shared buffers, not the intention. A warm table that stays below its target is an alert, not a silent state.
10. **Roles and audit.** **[Recommendation]** `kingres_admin` switches on and off and changes settings, `kingres_ops` starts and stops a warm-up run, `kingres_readonly` reads. Every change and every run is in the audit log.

**Part 1: warm-up from the console (M1).**

1. **The design and the REST contract first**, as for every phase ([ADR 0016](adr/0016-go-backend-react-frontend-openapi-first.md)): one design document for all four parts (M9), [`design/memory-warmup-phase20.md`](design/memory-warmup-phase20.md) (written, awaiting review), the contract in `kingres/api/openapi.yaml` (additive), and a review before code.
2. **The page Warm-up** of the console, with the switch of the feature and of each part, the settings, the tables, the servers and the runs. A table is also marked on its own page (the table page exists), and a server shows its warm set on its own page.
3. **The extensions it needs.** `pg_prewarm` warms relations of the database it is created in, and `pg_buffercache` is needed to name the relations of a database. **[Recommendation]** when the feature is switched on for a database, the two extensions are switched on in that database on every node through the registry of phase 15 (they are approved entries; a standby receives them from its primary), and switching the feature off leaves them, because an operator may use them.
4. **The size report per server.** For the chosen tables, each server reports for each of its instances (its own primary, the primary of the map group when it runs it, and the standby instances it runs): the relations of the table that exist there (found locally: the leaves of the partition tree, their indexes, optionally their TOAST relations; shadows of online operations and orphans of finished moves are left out), their size, the shared buffers, the quota and the physical memory. The report says for every instance whether the warm set fits within the budget.
5. **The memory advice.** From the report the cluster computes for every server the quota with which the warm set fits within the budget, never above the physical memory of the server (the existing check `exceeds_memory`), and says plainly when it cannot fit: fewer tables, more memory, or more servers and a rebalance. A server that runs several instances divides its memory among them; how the advice divides it is for the design. The administrator applies the advice for all servers at once; the manager leader then sets the quota on every server (a new internal operation, because the call that exists is local to one server), the servers show "restart pending", and the restart follows rule 3.
6. **The warm-up run**: one durable task of the task engine with a step per server, which can be paused, resumed and cancelled and survives a change of the manager leader. The `kingresd` of each server warms the relations of its own instances, standby instances too (it reaches them over the local socket, as it does today), under rules 5 and 6. The run is started by hand (all chosen tables, one table, one server) and reports per relation the blocks read and the time.
7. **The result.** The share of every chosen table that is in the shared buffers, per instance, and the totals of the instance (`pg_buffercache_summary()`), on the page and in the metrics. Reading the view `pg_buffercache` costs time in proportion to the size of the shared buffers, so it is read on request and at a set interval, never at the interval of the monitor (10 seconds). **[Recommendation]** between two readings the keeper uses the block-read counters of `pg_statio_user_tables` and `pg_statio_user_indexes`, which cost nothing: a warm table whose counter of blocks read from outside the shared buffers rises has lost pages.

**Part 2: automatic prewarm (M2).**

8. **The registry.** The entry `pg_prewarm` of `kingres/extensions/extensions.yaml` gets its preload library, the class of a library with workers and a rank, and its limit text is corrected. The generated files follow (`registry_gen.go` and `contrib/kingres_shard/src/ext_registry.h`), which makes this a change of `kingres_shard`'s source. The library is then added like `pgaudit` and `pg_cron`: `PUT /cluster/preload` with the check on a scratch instance, the restart of the standbys before the primaries and of the map group last, and `acknowledgeDowntime`. The Warm-up page offers the change and names the restart; it does not hide it.
9. **Its settings.** `pg_prewarm.autoprewarm` and `pg_prewarm.autoprewarm_interval` (how often the list of buffers is written; 300 seconds in PostgreSQL) are set from the Warm-up page through the push of settings of phase 13. The library needs worker slots (`max_worker_processes`): the registry records the slots of each library (`workerSlots`, 5 for `pg_cron`) but no code counts them today, so the phase adds the check before the change (design, section 14).
10. **What has to be shown by a test, not assumed**, on PostgreSQL 18 and 19: the automatic prewarm on a standby and after a promotion; a new standby made from a base backup, which copies the list of buffers of its primary; a restart after a crash; that the automatic prewarm stops when the shared buffers are full; and the order with the keeper of part 3 (the keeper looks at an instance only after its automatic prewarm has finished).

**Part 3: warm tables (M3).**

11. **The mark.** A warm table is a policy: the database, the table, and its options (task 15). **Decided (M7):** the policies are rows of the system database of the control plane (`kingres_cp`, a new migration), and not a catalog of `kingres_shard`: the control plane does the warming, every server already reads the system database through the leader, and the phase then adds no SQL object. The price, which the owner accepted, is that a table renamed or dropped by SQL is noticed by the next pass (the policy is shown as "table missing") and not at once. The alternative, a catalog table of `kingres_shard` that follows renames and drops, would be a change of the extension on every node.
12. **The keeper.** A job of the scheduler of the manager leader (the precedent is the job of the partition policies) that starts a warm-up task per server when a pass is due. A pass computes on each instance the relations that belong to the warm tables **now**, so a bucket that arrived, a new time partition and a new index are found without a hook of their own, and what left the node is forgotten. It warms what is cold or has lost pages, in the order of priority, within the budget.
13. **The events.** A pass runs at the set interval and soon after: the start of an instance, a promotion, the end of a bucket move or of a rebalance, the creation of a partition by a time-partition policy. Each event is a switch.
14. **Standbys.** **[Recommendation]** a warm table is warm on the standbys of its group as well (a switch, on by default once the feature is on), so that a failover does not land on a cold cache. The price is the memory of the standby; the budget counts it on the standby's instance.
15. **Table kinds and options per table**: indexes (on), TOAST (off), priority, the target share (for example 95 percent), standbys. A hash-distributed table: its bucket partitions on each node. A reference table: the whole table on every node. A table of a distributed schema: the node that holds the schema. A time-partitioned table: all partitions or **only the newest N**, which is the usual wish for time series. A columnar table: `pg_prewarm` reads the whole main fork, every column, so the size counted is the whole table (**[Needs verification]** by a test, with the columnar custom scan). Ledger tables and their history tables are ordinary tables. Shadows and orphans are never warmed.
16. **The budget** (rule 7): the share of the shared buffers that warm tables may take, per cluster with an override per server; the refusal with figures; the state "over budget"; the alert.
17. **Display and alerts.** Per table and per instance: size, share in memory, state (off, warming, warm, below target, over budget, waiting for another operation, table missing), the last pass and its reason. Alerts: a warm table below its target for longer than a set time; a server over budget; a warm-up that keeps failing.

**Part 4: the memory architecture (M4).**

18. **A memory profile** in place of the one fixed ratio. **[Recommendation]** three profiles and a custom one, chosen per server at the setup and later on the server's page: `balanced` (today's values, and the default, so nothing changes for a cluster that does not choose), `cache` (a larger share for the shared buffers, for clusters that use warm tables; **[Recommendation]** at most 40 percent of the quota: the PostgreSQL documentation says that more than 40 percent of the memory for `shared_buffers` is unlikely to work better than less), `analytic` (a derived `work_mem` and more memory for maintenance, for clusters that mostly scan), and `custom` (the ratios as numbers). The formula is moved to one place. A page read into the shared buffers is usually also in the cache of the operating system, so a larger share is not free; the ratios are fixed only after the measurements of task 21. A change is a restart under rule 3.
19. **Huge pages and the host.** PostgreSQL's default is `huge_pages = try`, so what is missing is the reservation in the operating system, which needs root, and `kingresd` does not run as root. **[Recommendation]** the server page shows `huge_pages_status`, the number of huge pages the instance needs (`shared_memory_size_in_huge_pages`) and what the host has reserved; the guide and a script of the package that an operator runs as root make the reservation; the parameter stays refused on the Configuration page. The same report shows, read-only, the host settings that matter for memory (transparent huge pages, swappiness, overcommit) with the value the guide recommends. The root-owned helper of phase 19 is **not** widened for this: it installs signed packages and nothing else ([ADR 0036](adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md)).
20. **The WAL on a separate device.** The contract field `dataPaths.walDirectory` becomes real for a new server and for a server that joins (`initdb --waldir`), with the checks that the log directory has (an absolute clean path, exists, writable by `kingresd`; the log directory is not checked for being empty) and the rule of `initdb --waldir` (the directory is absent or empty) and one more (not on the device of the data directory, else a warning). **Decided (M8):** moving the WAL of an existing server is part of the phase, as a task of its own with the instance stopped, started by an administrator, standby instances first; it is built last. Backups, the base backup of a new standby and the cleanup of a removed server must follow the directory.

**Common tasks.**

21. **Measurements** (they come before the defaults are fixed, and their results go into the work log): reads of a cold and of a warm table (point reads and scans, distributed and reference, heap and columnar); the time and the read rate of a warm-up at several limits; the effect of a running warm-up on a write load and on the lag of the standbys; the cost of reading `pg_buffercache` at several sizes of the shared buffers; how long a warm table stays warm under memory pressure with and without the keeper; the profiles against each other. The workloads are shared with phase 17, which measures the cluster as a whole; this phase needs only its own figures and does not wait for phase 17.
22. **Interfaces.** The REST contract; the console (the page Warm-up, the table page, the server page, the setup form); the same operations in `kingres-cli`, with commands, tests, documentation and packaging, as the project requires for every REST or operator change.
23. **Tests**, on both majors. Rule 1: with the feature off, no session, statement, job or task of it exists, also after an upgrade from 0.2.0. A run brings a table to its target on every instance, standby instances too. An `ALTER TABLE` during a warm-up is not delayed beyond the lock timeout and no user statement queues behind it. A warm-up during a bucket move, a rebalance, a failover and a change of the manager leader gives way and resumes. The budget refuses, and a bucket that arrives on a full node gives "over budget" and the alert. A dropped and a renamed warm table. A restart restores the buffers by the automatic prewarm, on a primary and on a standby. Switching off stops everything at the next chunk. A quota from the advice that the host cannot honour is refused before any restart. A wrong WAL directory is refused at the setup.
24. **Documentation.** A page of the guide on memory (what "warm" means and does not mean, sizing, the profiles, huge pages, the WAL directory), `guide/limitations.md`, the release notes, the wiki.

**Settings** (all in the console, by REST and in `kingres-cli`; the values are **[Recommendation]** until task 21).

| Setting | Default | Meaning |
|---|---|---|
| The feature | off | Rule 1 |
| Manual warm-up, automatic prewarm, warm tables, memory advice | each off | Rule 2; each part is switched on by itself |
| Read limit per instance | 64 MB per second | Rule 6 |
| Chunk | 1024 blocks (8 MB) | Rule 5 |
| Lock timeout of a chunk | 100 ms | Rule 5 |
| Largest lag of the standbys | the cluster's `maxStandbyLagBytes` | Rule 6 |
| Hours in which warming may run | always | For clusters that want it outside working hours |
| Budget | 50 percent of the shared buffers, override per server | Rule 7 |
| Interval of the keeper | 5 minutes | Task 12 |
| Interval of the reading of `pg_buffercache` | 5 minutes, and on request | Task 7 |
| Events that start a pass | start, promotion, end of a move, new partition: each on | Task 13 |
| Warm the standbys | on | Task 14 |
| Per table: indexes, TOAST, newest N partitions, priority, target | on, off, all, 100, 95 percent | Task 15 |
| Alert: below target for longer than | 15 minutes | Task 17 |
| Interval of the list of the automatic prewarm | 300 seconds | Task 9 |
| Memory profile of a server | `balanced` | Task 18 |

**Open decisions.** The owner decided on 2026-11-29 the release (M6; the recommendation had been stages), where the mark lives (M7) and the move of an existing WAL (M8). One decision stays open, and it cannot be taken before the measurements: **M-d**, the ratios of the profiles, after task 21.

Dependencies. The phase is built for the same release as phase 19 and touches the same parts: the control plane, the console, the REST contract, `kingres-cli`, and besides them the extension registry and the packaging (the script of task 19). The two phases must not collide: each revision of the REST contract and each migration of the system database is taken by one of them at a time. Task 8 regenerates a header of `contrib/kingres_shard`, so the rule of one line of work at a time on that extension applies to it; by decision M7 the phase adds no SQL object. It needs nothing from phases 16 to 19, and it does not wait for phase 17, which comes after 0.3.0: the measurements of task 21 are its own.

### Risks

| Risk | Evidence | Mitigation (recommendation) |
|---|---|---|
| Annual rebase cost on each new major | The Cloudberry upgrade involved 5,700+ commits; Yugabyte stayed on PG11 for years | A minimal core patch set, logic in extensions, a stable base version |
| The maintenance tax of every feature on sharding | Timescale multi-node was removed | Automated tests of every feature on a cluster, a limited and documented support scope |
| Anomalies without a global snapshot | Citus also has no global snapshot | Documentation, routing transactions to a single shard; phase 8 (in design) removes the fractured-read part of it when switched on; causal order and write skew stay |
| The coordinator as a SPOF and DDL bottleneck; rebalance and topology changes paused until the map group's failover completes | Inference | A synchronous replica and Patroni for the map group, a map cache on routing nodes, metadata synchronization to all nodes |
| A server that takes over a failed neighbor runs two primaries and about double the write load | Inference from the chained placement | Capacity headroom, the "restore preferred primaries" action, alerts in the panel |
| An uninitialized node's setup wizard is claimed by someone else on the network | Inference | One-time setup token, localhost-only until it is used |
| AGPL in Citus | PGXN | Conceptual rebuild, not copying |
| Trademark | PGCAC policy | The name KingresDB, no Slonik or Postgres in the name/domain, legal review |
| The ledger only detects, it does not prevent | MS Learn | External anchoring, a witness, prohibition in the core |
| Ledger and determinism in model 2 | The IBM restrictions, CometBFT | Replicated SQL is not built; phase 8 builds witnesses and a notary of checkpoints that execute no SQL (ADR 0033) |
| Dependence on a background knowledge base | Several sections above | Tick off the "Needs verification" list before starting each phase |

### Decisions

**Status (2026-11-14):** the project owner accepted the recommended option for all ten decisions below. The repository of decision 2 is the private repository `KingresDB/Kingres`. Each decision is recorded as an ADR in [adr/](adr/README.md).

The table is kept as the record of the options that were considered.

| # | Decision | Options | Recommendation | Needed before |
|---|---|---|---|---|
| 1 | Base PostgreSQL version | PG18 (`REL_18_STABLE`); PG19 after its GA | PG18 now, and rebase to PG19 once the tooling around it has caught up | Phase 0 |
| 2 | Repository | Hosting account or organization, public or private; one repository or two | One repository: the fork, with the extensions under `contrib/` and the control plane and panel in top-level directories | Phase 0 |
| 3 | License of KingresDB's own code | PostgreSQL License; Apache-2.0; AGPL; proprietary | PostgreSQL License, the same as upstream. Anything other than AGPL means no Citus code can be copied | Phase 0 |
| 4 | Build environment on the developer's Windows machine | WSL2 (Ubuntu); Docker | WSL2 for daily work, Docker for CI images | Phase 0 |
| 5 | What to build first after phase 0 | Sharding MVP; ledger; panel | Sharding MVP, following the roadmap. The ledger does not depend on sharding and can be moved earlier | Phase 1 |
| 6 | Replica count: per database or per cluster | Per cluster, with a per-database durability level; per database, using logical replication or separate node pools | Per cluster. Physical replication copies a whole PostgreSQL instance, so a per-database count needs logical replication, which is slower and does not carry DDL | Phase 4 |
| 7 | Failover engine | Patroni bundled in the package; failover implemented in the agent | Patroni bundled. **Changed later:** failover is implemented in `kingresd` ([ADR 0021](adr/0021-failover-in-kingresd.md)) | Phase 5 |
| 8 | Blockchain scope | Ledger tables and external anchoring only; also multi-node consensus | Ledger and anchoring only, unless there is a concrete consortium use case | Phase 6 |
| 9 | First operating system for the package | Ubuntu/Debian; RHEL family | Ubuntu 24.04 LTS and Debian first | Phase 3 |
| 10 | Panel accounts | PostgreSQL roles; a separate panel user store | PostgreSQL roles, one user list | Phase 4 |

**Note of 2026-11-20 on decision 3:** the project owner chose the AGPL, not the recommended PostgreSQL License: KingresDB's own code is AGPL-3.0-only since 2026-11-15 ([ADR 0024](adr/0024-agpl-for-kingresdb-code.md), which supersedes [ADR 0004](adr/0004-postgresql-license-no-citus-code.md) in its choice of licence). PostgreSQL's own code keeps the PostgreSQL License. Other statements of this document that recommend the PostgreSQL License for KingresDB's own code are superseded by that ADR in the same way.

Not a design decision but still open: a legal review of the name and of the trademark policy before any public release.

## Conclusion

Taken together, the evidence gives a simple conclusion: the main value of KingresDB lies in thin, maintainable added logic, not in a deep fork. The experience of Postgres-XL, Greenplum and Timescale shows that the real cost of any sharding fork is "tracking upstream", and the combination of sharding and a ledger is an open design space: no source was found for cross-shard inclusion proofs in PostgreSQL systems, so the aggregate-digest design above is a design proposal, not a proven solution, and it can become a product differentiator, provided it is validated early with a prototype.

The second conclusion concerns priority order. The market has shown that a centralized ledger with an external digest (SQL Ledger, immudb) has survived, while multi-node blockchain databases have either been abandoned or turned into application chains; so treat the ledger as the main product and consensus as an optional experiment. And because no Couchbase-like panel for sharded PostgreSQL was found in the sources, investing in a control plane with a task engine, a resumable rebalance and failover safety rules probably gives the greatest operational differentiation over Citus and the routers; this assessment is an inference, not the result of a market study.
