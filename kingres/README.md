<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/svg/kingres-db-horizontal-color-dark.svg">
    <img src="brand/svg/kingres-db-horizontal-color-light.svg" alt="KingresDB" width="420">
  </picture>
</p>

# KingresDB

KingresDB is a thin fork of PostgreSQL that adds three main things. It also ships analytics extensions, export and import of tables and databases, and a standalone verifier (see the repository map below):

- **Sharding.** Tables are split into a fixed number of hash buckets spread over several servers. The logic lives in an extension (`kingres_shard`), not in the executor.
- **A tamper-evident ledger.** Ledger tables keep a hash chain and Merkle blocks, so changes to history can be detected, with digests that can be anchored outside the database (`kingres_ledger`).
- **An admin panel.** Every node serves a web panel and a REST API for creating or joining a cluster, managing databases, users, servers, rebalance and failover. The pattern follows the Couchbase cluster manager.

KingresDB is built for PostgreSQL 18 and for PostgreSQL 19 from one source: every extension builds and passes its tests on both majors ([ADR 0023](docs/adr/0023-one-extension-source-for-several-majors.md)).

KingresDB is derived from PostgreSQL. It is not PostgreSQL, and it is not endorsed by the PostgreSQL project. The name "KingresDB" deliberately avoids the PostgreSQL marks; see the trademark section of the architecture document.

The design is in [docs/architecture.md](docs/architecture.md). It separates sourced facts, **[Recommendation]** design decisions and **[Needs verification]** items. Documents derived from it keep that distinction.

## Status

There is one product branch per PostgreSQL major, with the same KingresDB code on each: `kingres-18` on upstream tag `REL_18_7`, and `kingres-19` on `REL_19_0` (PostgreSQL 19.0); see [docs/dev/releases.md](docs/dev/releases.md). The state is that of release 0.3.0 (2026-12-05; the tags are `kingres-0.3.0-pg18` and `kingres-0.3.0-pg19`); the notes are in [CHANGELOG.md](CHANGELOG.md). The releases 0.1.0 and 0.1.1 (2026-11-28), 0.2.0 (2026-11-30), 0.2.1 and 0.2.2 (both 2026-12-02) and 0.2.3 (2026-12-04) are superseded. The release pages are [kingres-0.3.0-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.3.0-pg18) and [kingres-0.3.0-pg19](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.3.0-pg19); each carries the Debian package, the RPM packages, the image archive and the signed checksums of its major. The files of the verifier are on the page of [kingres-0.1.0-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.1.0-pg18). How to download, check and install them: [docs/guide/install.md](docs/guide/install.md#download-a-release). The table is the state of the code by phase of the roadmap in [docs/architecture.md](docs/architecture.md). The REST contract is 0.41.0. "Done" means written, tested and reviewed where the work log says so.

| Phase | State | Detail |
|---|---|---|
| 0 Foundation, rebrand, AGPL | Done | [ADR 0024](docs/adr/0024-agpl-for-kingresdb-code.md) |
| 1 Sharding MVP, 2 Distributed DML and DDL, two-phase commit, reference tables | Done | [shard-mvp](docs/design/shard-mvp.md), [shard-phase2a](docs/design/shard-phase2a.md) |
| 2b Pushdown, row router, colocated joins | Done | [shard-phase2b](docs/design/shard-phase2b.md) |
| 3 Control plane, REST API, console, package | Done | [control-plane-2](docs/design/control-plane-2.md), [control-plane-3](docs/design/control-plane-3.md) |
| 4 Bucket movement and rebalance | Done | [shard-phase4](docs/design/shard-phase4.md) |
| 5 High availability | Done: standbys, failover, automatic failover, planned switchover, restore of preferred primaries, switchover and hard failover of the map group (`lostServerId`), local release of a held map group, and escrow of the CA key (off until switched on) | [ha-phase5](docs/design/ha-phase5.md), [ha-phase5-part2](docs/design/ha-phase5-part2.md) |
| 6 Ledger | Done (`kingres_ledger` 0.3, the verifier, the Ledger page) | [ledger-mvp](docs/design/ledger-mvp.md), [ledger-0.2](docs/design/ledger-0.2.md) |
| 7 Signing, anchoring, publication, aggregate digest | Done, except step 24 (an external signer command, publication mirrors, the anchor probe from another server), which is not built, and except the check `anchors` of a ledger verification and the scheduled audit of the publication (step 20 of the design), which answer 422 `unsupported_operation` (phase 18) | [ledger-phase7](docs/design/ledger-phase7.md) |
| 8 Global snapshot, multi-node ledger | In design since 2026-11-28; parts built on unmerged branches of another line of work (the witness layer of the ledger; the notary and the control-plane part of atomic visibility in progress), nothing merged; no fixed release: it ships in the next release once all its increments are finished ([ADR 0058](docs/adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)) | [atomic visibility](docs/design/phase8-atomic-visibility.md), [multi-node ledger](docs/design/phase8-multinode-ledger.md) |
| 9 Table lifecycle | Done, including distribute with related tables and the operation indicator of a table | [shard-phase9](docs/design/shard-phase9.md) |
| 10 Elasticity | Done: strategies, weights, automatic mode, drain (with the hand-over of the map group), bucket split, the standby lag rule | [shard-phase10](docs/design/shard-phase10.md) |
| 11 Distributed schemas | Done, including schema items in rebalance plans and the drain | [shard-phase11](docs/design/shard-phase11.md) |
| 12 Real-time analytics | Done: `kingres_sketch` 1.0, `kingres_columnar` 0.2, `kingres_timepart` 0.3; repartitioned joins, `MERGE`, columnar tables and approximate `count(DISTINCT)` in `kingres_shard` 0.9; time partitioning of distributed tables; control plane and console | [queries](docs/design/analytics-phase12-queries.md), [storage](docs/design/analytics-phase12-storage.md) |
| 13 Configuration from the console | Done | [config-phase13](docs/design/config-phase13.md) |
| 14a Table CSV export and import | Done | [data-export-import](docs/design/data-export-import.md) |
| 14b, 14c Database export and import | Done; the archive is checked as hostile input | [data-export-import](docs/design/data-export-import.md) |
| Security hardening of the extensions, `pg_stat_statements` and PL/pgSQL | Done: the extensions do not trust a schema that another role can write to; `pg_stat_statements` is preloaded and created in every database made by `kingresd`; `plpgsql` is in every such database | [operator guide](docs/guide/operator-guide.md#14-query-statistics-pg_stat_statements-and-plpgsql) |
| 15 Management of third-party extensions | Done in 0.2.0: the registry, cluster-wide install, the preload allowlist, the console and `kingres-cli`, and the packaging of pgvector and pgaudit (in the Debian package, the image and the RPM packages of el9, el10, fc44 and fc45); pg_cron was taken out of 0.2.0 and is bundled and switchable through the control plane from 0.2.1; the pushdown for pgvector and PostGIS, and PostGIS itself, are not built; not part of 0.1.x | [design](docs/design/extension-management-phase15.md) |
| 16 Build options of the released packages (GSSAPI, LDAP, PAM, PL/Python, PL/Perl, JIT on; PL/Tcl and NLS only on request) and extension packages (RPM targets, a `kingres-dev` package) | Minimal scope built and released in 0.3.0 (2026-12-05; scope decided by the owner on 2026-12-03): GSSAPI, LDAP and PAM are on in the Debian package, the RPMs and the image, with the control-plane parts (contract 0.40.0); the stored LDAP bind password is held out (ADR 0062). The package split, `kingres-dev`, PL/Python, PL/Perl, JIT and the RPM extension packages come later | [design](docs/design/build-options-phase16.md), [architecture.md](docs/architecture.md#phase-16-build-options-of-the-released-packages-and-extension-packages-added-2026-11-29), ADRs [0041](docs/adr/0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md) to [0046](docs/adr/0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md) |
| 17 Benchmarking, chaos testing and performance (cluster benchmarks against PostgreSQL with Patroni, a chaos harness, performance work driven by them) | Designed (2026-11-29), owner decisions recorded 2026-11-30 (ADR 0056); planned for release 0.4.0 as its last item (ADR 0058): run when phases 22, 23 and 24 and every earlier phase are finished, before 0.4.0 is released, on 0.4.0's code; not built | [design](docs/design/benchmark-chaos-phase17.md), [architecture.md](docs/architecture.md#phase-17-benchmarking-chaos-testing-and-performance-added-2026-11-29) |
| 18 Ledger: trust anchors completed (the `anchors` check and the scheduled publication audit; real-authority runs) | Task 1 built (ships in release 0.2.1, decision L2): the check `anchors` of a verification and the scheduled audit of the publication, with the console and `kingres-cli` (contract 0.36.0; [ADR 0059](docs/adr/0059-the-server-checks-its-own-anchors-and-audits-its-own-publication-and-says-what-that-does-not-prove.md)). Task 2 (runs against real authorities) is not done: decision L1 of 2026-11-29 limits it to the public OpenTimestamps calendars, and RFC 3161 stays tested against the local fake only | [architecture.md]() |
| 19 Upgrade of a cluster from the console (the package from the GitHub releases or an upload, verification on every server, a root-owned helper, preflight, one task that upgrades the servers and then the extensions) | Done in 0.3.0 (2026-12-05). **Designed in detail (2026-11-29); the root-owned helper exists as code with unit tests, and is built into the Debian and RPM packages with its socket and service units (package tests, 2026-12-04; not reviewed independently); the contract (0.39.0), the handlers, the service, the store, the GitHub client, the helper client, the upload, `kingres-cli upgrade`, the console page, the step list of the task with fakes and the release side (several keys, the manifest, the key directory) exist as code with unit tests; the backend that asks the servers (the six internal calls between servers, the Fetcher, the Planner with the facts of the preflight, the Cluster of the steps) exists with fakes and is wired into kingresd; every port of the run (the groups, standbys, leases, `check_cluster()`, the alerts, the extensions, the health of a server, the configuration push of the routing settings, the restore of the primaries, the janitor of the other servers) is connected with fakes and the catalog is tested against the tables; no atomic visibility mode exists in the tree; the 25 cluster tests of the run pass on PostgreSQL 18 and 19 (one intermittent stall, in the Wait steps holding the loop of the task engine, was found by them and fixed); released in 0.3.0. The upgrade helper ships in the Debian package and the RPMs (root, a socket with a peer check), not in the container image.** Decided by the owner on 2026-11-29: the source, the helper, the pause of writes, the stop state, no automatic start, the upload for clusters without outbound access, the rotation of the release key and the local step for a key that is not endorsed | [architecture.md](docs/architecture.md#phase-19-upgrade-of-a-cluster-from-the-console-added-2026-11-29), [ADR 0035](docs/adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md), [0036](docs/adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md), [0037](docs/adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md), proposed [0038](docs/adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md) and [0039](docs/adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md), [design/cluster-upgrade-phase19.md](docs/design/cluster-upgrade-phase19.md), [the helper](verifier/cmd/kingres-upgrade-helper/README.md) |
| 20 Memory warm-up of tables from the console (a Warm-up section that sizes the memory of each server and warms the chosen tables on every server, the automatic prewarm after a restart, warm tables kept warm by a keeper within a budget, a memory profile, huge pages and a separate WAL directory) | Done in 0.3.0 (2026-12-05; contract 0.41.0, migration 0049): the whole phase is in the release, off by default (a master switch and one switch per part: manual warm-up, automatic prewarm, warm tables, memory advice, memory profiles, moving the WAL); the measurements of its effect are partial (the CHANGELOG and the limitations page say what was and was not measured) | [architecture.md](docs/architecture.md#phase-20-memory-warm-up-of-tables-from-the-console-added-2026-11-29), [ADR 0047](docs/adr/0047-tables-are-kept-in-memory-by-warming-them-and-the-feature-is-off-until-an-administrator-switches-it-on.md), [0048](docs/adr/0048-the-mark-of-a-warm-table-is-a-policy-in-the-system-database-of-the-control-plane.md), [0049](docs/adr/0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md), [0050](docs/adr/0050-kingresd-prepares-the-wal-directory-itself-with-cap-chown-below-a-fixed-list-of-mount-roots.md) (superseded), [0051](docs/adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md) |
| 21 KingresDB on Kubernetes (a Helm chart, then an operator that manages pods, volumes, scaling and upgrades and leaves failover to `kingresd`) | Done in 0.3.0 (2026-12-05): the chart `kingres-cluster` and the operator, with phases 16, 19 and 20; designed (2026-11-29), owner decisions K-a to K-q recorded 2026-11-30 (ADR 0053). Upgrades on Kubernetes are manual (R-P21-4: the operator answers `UpgradeUnsupported`); the container variant of the helper comes later | [architecture.md](docs/architecture.md#phase-21-kingresdb-on-kubernetes-a-helm-chart-and-an-operator-added-2026-11-29), [design](docs/design/kubernetes-phase21.md) |
| 22 Backup and restore (incremental physical backups, a WAL archive, repositories on S3-compatible storage and directories, a cluster restored to a coordinated restore point, one database or one table restored through a scratch restore; in the console and `kingres-cli`) | Designed and decided (owner, 2026-11-30: PostgreSQL native incremental backup with a project-written repository layer, S3 and directory repositories, restore of cluster, database and table in one phase); planned for release 0.4.0 as its first item (ADR 0058); not built | [architecture.md](docs/architecture.md#phase-22-backup-and-restore-added-2026-11-29), [design](docs/design/backup-restore-phase22.md) |
| 23 Clone and snapshot of a database and of a table (a clone as a template or with data, snapshots and going back; in the console and `kingres-cli`) | Planned for release 0.4.0 (after phase 22; before phase 24 and phase 17; table snapshots in the same release; ADR 0058); designed (2026-11-29), owner decisions C-a to C-n recorded 2026-11-30 (ADR 0054); depends on two new extension functions (kingres_shard, kingres_ledger); not built | [architecture.md](docs/architecture.md#phase-23-clone-and-snapshot-of-a-database-and-of-a-table-added-2026-11-29), [design](docs/design/clone-snapshot-phase23.md) |
| 24 Live transfer of a database, in and out (from another PostgreSQL into KingresDB and from KingresDB into another PostgreSQL, by logical replication, with a cutover started by an administrator; in the console and `kingres-cli`) | Planned; designed (2026-11-29), reviewed and corrected; the owner decided its questions on 2026-11-30: the incoming direction by an applier of the control plane through the router (M2), the outgoing direction push first and pull later (pull is not offered until push exists), PostgreSQL 15 to 19 on the other side, structure changes detected and stopped, user-made publications watched with alerts only, failover-safe slots off by default with an administrator switch, bucket moves refused during an outgoing transfer with a way to end it, the bound on the remote role not weakened, both directions together in release 0.4.0 after phase 22 (ADR 0058: 0.4.0 carries phases 22, 23, 24 and 17, in this order); not built | [architecture.md](docs/architecture.md#phase-24-live-transfer-of-a-database-in-and-out-added-2026-11-29), [design](docs/design/live-transfer-phase24.md) |
| 25 Change data capture from other databases (PostgreSQL natively; MySQL and MariaDB, SQL Server, Oracle and DB2 through Debezium in an optional package; a complete copy, then a permanent read-only mirror of every change; in the console and `kingres-cli`) | Planned; designed (2026-12-05), reviewed independently and corrected; awaits the owner's decisions (P25-1 to P25-14) and its release; builds on phase 24; not built | [architecture.md](docs/architecture.md#phase-25-change-data-capture-from-other-databases-added-2026-12-05), [design](docs/design/cdc-phase25.md) |

The detail of each phase, with every review and what it found, is in the [work log](docs/worklog.md) and in [docs/reviews/](docs/reviews/); the extension READMEs list the limits of each extension.

## Repository map

The repository root is the PostgreSQL source tree (the fork). KingresDB's own code is in two places: its extensions under `contrib/`, and the top-level `kingres/` directory.

| Path | Contents |
|---|---|
| `contrib/kingres_shard/` | Sharding extension (C): catalog, bucket mapping, planner and executor hooks, two-phase commit, background worker, bucket movement. |
| `contrib/kingres_ledger/` | Ledger extension (C): ledger tables, block builder, digest and verify functions. |
| `contrib/kingres_columnar/` | Columnar storage (C): a table access method that stores a table column-wise with compression for analytic scans. It is append-only, has B-tree indexes and a parallel scan, and can be in a publication. Its reviews are listed in [docs/reviews/](docs/reviews/) and its limits are in its README. |
| `contrib/kingres_sketch/` | Approximate aggregates (C): distinct count, top-n and percentiles, with partial aggregation that the shard groups compute. |
| `contrib/kingres_timepart/` | Time partitioning (SQL and PL/pgSQL): partitions created ahead of time and retention by policy, for ordinary tables and for user-partitioned distributed tables; old partitions can be converted to columnar storage and back. The control plane has policies and a scheduler for it. |
| `kingres/api/` | The OpenAPI contract (`openapi.yaml`). The REST API and the web client are generated from or checked against it. |
| `kingres/extensions/` | The registry of the extensions that may be switched on (phase 15): `extensions.yaml` (reviewed like code; only the entries the owner approved and the refused ones), a recipe per supported entry, and the generated C header for `kingres_shard`. No binary is kept in git. |
| `kingres/control-plane/` | Go code: `kingresd` (agent, manager, client router, REST API) and `kingres-watchdog`; `kingres-cli` is its command-line client (`cmd/kingres-cli`). |
| `kingres/web/` | The admin panel: Vue 3 and TypeScript single-page application. |
| `kingres/verifier/` | Standalone command-line verifier for ledger digests and proofs. It does not trust the database. |
| `kingres/packaging/` | The single `kingres` package: `.deb`, Docker image, systemd unit, the release script. |
| `kingres/dev/` | Developer scripts. |
| `kingres/docs/` | All KingresDB documentation. |
| everything else | Upstream PostgreSQL, changed only through the documented core patches. |

The full tree and the rule for where new code goes are in [docs/dev/repository-layout.md](docs/dev/repository-layout.md).

## Documents

Start here:

- [docs/architecture.md](docs/architecture.md) - design, evidence and open decisions.
- [docs/dev/getting-started.md](docs/dev/getting-started.md) - set up a development machine and build.
- [docs/worklog.md](docs/worklog.md) - dated record of work done.
- [docs/guide/README.md](docs/guide/README.md) - the user guide: quickstart, installation, operator guide, upgrade, limitations.
- [CHANGELOG.md](CHANGELOG.md) - what each release changes.

Developer standards:

- [docs/dev/coding-standards.md](docs/dev/coding-standards.md) - standards per language, with the enforcing tool.
- [docs/dev/repository-layout.md](docs/dev/repository-layout.md) - directory tree and placement rules.
- [docs/dev/core-patches.md](docs/dev/core-patches.md) - register of changes to upstream files.
- [docs/dev/upstream-sync.md](docs/dev/upstream-sync.md) - branches, rebasing, new major versions.
- [docs/dev/releases.md](docs/dev/releases.md) - one release per PostgreSQL major: the product branches, how a change reaches each, what a release consists of.
- [docs/dev/testing.md](docs/dev/testing.md) - test strategy and the definition of done.
- [docs/dev/documentation.md](docs/dev/documentation.md) - what is documented where.

Decisions:

- [docs/adr/README.md](docs/adr/README.md) - index of architecture decision records and how to add one.

## License

KingresDB's own code (everything under `kingres/` and `contrib/kingres_*`) is released under the GNU Affero General Public License, version 3 (`AGPL-3.0-only`); the text is in [LICENSE](LICENSE) and at the top of the repository. PostgreSQL's code stays under the PostgreSQL License: the upstream `COPYRIGHT` file is kept unchanged. [COPYRIGHT](COPYRIGHT) says which licence covers which part, and [ADR 0024](docs/adr/0024-agpl-for-kingresdb-code.md) records the decision. See [docs/dev/coding-standards.md](docs/dev/coding-standards.md) for the file header convention.
