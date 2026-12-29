<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="kingres/brand/svg/kingres-db-horizontal-color-dark.svg">
    <img src="kingres/brand/svg/kingres-db-horizontal-color-light.svg" alt="KingresDB" width="420">
  </picture>
</p>

KingresDB
=========

KingresDB (short name `kingres`) is a database derived from PostgreSQL.  It
adds sharding, a tamper-evident ledger with a standalone verifier, a cluster
control plane with a REST API and a web console, and analytics extensions
(approximate aggregates, time partitioning, columnar storage).  Most of the
new behaviour is in extensions (`contrib/kingres_*`) and in the `kingres/`
directory; the rest of this tree is the PostgreSQL source it is based on.  It
is built for PostgreSQL 19 (this branch) and for PostgreSQL 18 (branch
`kingres-18`), from one source of each extension.

**Status.**  The current release is 0.6.1 (2026-12-30), tagged
`kingres-0.6.1-pg18` and `kingres-0.6.1-pg19`; the GitHub releases
[kingres-0.6.1-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.6.1-pg18)
and
[kingres-0.6.1-pg19](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.6.1-pg19)
carry the `.deb` packages (Ubuntu 24.04, Debian 12 and Debian 13, each for PostgreSQL 18 or 19 on its own page), the RPM packages, the container images and the signed
checksums; the images are also on
[Docker Hub](https://hub.docker.com/r/kingres/kingres) and, from 0.3.1, on GitHub Packages (`ghcr.io/kingresdb/kingres`) (how to
check and install them: [kingres/docs/guide/install.md](kingres/docs/guide/install.md#download-a-release)).
The releases 0.1.0, 0.1.1 (both 2026-11-28), 0.2.0 (2026-11-30), 0.2.1 and 0.2.2 (both 2026-12-02) 0.2.3 (2026-12-04), 0.3.0 (2026-12-05), 0.3.1 (2026-12-07), 0.4.0 (2026-12-12), 0.4.1 (2026-12-13), 0.5.0 (2026-12-15), 0.5.1 (2026-12-16), 0.5.2 (2026-12-17), 0.5.3 and 0.5.4 (both 2026-12-19), 0.5.5 (2026-12-20), 0.5.6 (2026-12-21) and 0.6.0 (2026-12-29) are superseded; 0.1.0 has a wrong
answer of the pushdown of some outer joins, which 0.1.1, 0.2.0, 0.2.1, 0.2.2, 0.2.3, 0.3.0, 0.3.1, 0.4.0, 0.4.1, 0.5.0, 0.5.1, 0.5.2, 0.5.3, 0.5.4, 0.5.5, 0.5.6, 0.6.0 and 0.6.1 fix.
The release contains every phase of the roadmap that was built; from 0.4.0 also phase 8 (atomic
visibility of distributed transactions and a multi-node ledger), the phases 22 (backup and restore), 23 (clone and
snapshot) and 24 (live transfer of a database), the shared credential store, adoption of an existing database, the upgrade
of a Kubernetes cluster by the operator and the Debian 12 and 13 packages (phase 16 in its minimal
scope, phase 19 (the upgrade of a cluster from the console), phase 20 (memory warm-up) and phase 21 (a Helm chart and an
operator for Kubernetes) are part of 0.3.0, 0.3.1, 0.4.0 and 0.4.1; from 0.5.0 (and in 0.5.1, 0.5.2, 0.5.3, 0.5.4, 0.5.5, 0.5.6, 0.6.0 and 0.6.1) also the rest of phase 16 (PL/Python, PL/Perl, JIT off by default, `kingres-dev` and optional packages, the `-full` image), the incoming live transfer of phase 24 and phase 25 (change data capture from PostgreSQL, MySQL, MariaDB, SQL Server, Oracle and Db2, with the optional package `kingres-cdc` and the `-cdc` image), and the tooling of phase 17 (its comparison campaign has not been run and no figure exists); the check `anchors` of a ledger
verification and the scheduled audit of the publication, task 1 of phase 18, are part of
0.2.1).  Management of third-party
extensions (phase 15, with pgvector, pg_cron and pgaudit bundled; pg_cron was out of 0.2.0 and is back, off until switched on) and the
command-line client `kingres-cli` are part of it.
Sharding, query pushdown, table lifecycle, elasticity, distributed schemas, high
availability, the ledger with its verifier, signing and anchoring, the control
plane and the console, analytics, configuration from the console and the export
and import of tables and databases are built.  The README of the project states
the exact state of every phase, and
[kingres/docs/guide/limitations.md](kingres/docs/guide/limitations.md) lists what
KingresDB does not do.  Failover came with 0.2.0: test your recovery
procedure before you rely on it.

**Web console.**  Every server serves a web console on its REST port:
the health of the cluster, servers and standbys, databases and shards, mirrors
of other databases, the ledger, backup, failover and rebalancing, roles,
settings and the SQL workbench.  The screenshot is the dashboard of the
console of release 0.5.4 on a three-server demo cluster.  The [Console Tour](https://github.com/KingresDB/Kingres/wiki/Console-Tour)
on the wiki walks through every area with a screenshot.

<p align="center">
  <img src="kingres/docs/images/console-overview.png" alt="The dashboard of the KingresDB web console: summary cards for cluster health, servers, alerts and running tasks, and charts of the last hour" width="900">
</p>

- [kingres/README.md](kingres/README.md): the status of every phase, the
  repository map and the documentation.
- [Wiki](https://github.com/KingresDB/Kingres/wiki): a guide to the design, the
  components, building, installing and development.
- [LICENSE](LICENSE): KingresDB's own code is under AGPL-3.0-only; PostgreSQL's
  code keeps its licence ([COPYRIGHT](COPYRIGHT)).
- [Contributing](.github/CONTRIBUTING.md), [security
  policy](.github/SECURITY.md) and [code of
  conduct](.github/CODE_OF_CONDUCT.md).

KingresDB is derived from PostgreSQL.  It is not PostgreSQL, and it is not
endorsed by the PostgreSQL project.  The original PostgreSQL README follows
unchanged.

PostgreSQL Database Management System
=====================================

This directory contains the source code distribution of the PostgreSQL
database management system.

PostgreSQL is an advanced object-relational database management system
that supports an extended subset of the SQL standard, including
transactions, foreign keys, subqueries, triggers, user-defined types
and functions.  This distribution also contains C language bindings.

Copyright and license information can be found in the file COPYRIGHT.

General documentation about this version of PostgreSQL can be found at
<https://www.postgresql.org/docs/19/>.  In particular, information
about building PostgreSQL from the source code can be found at
<https://www.postgresql.org/docs/19/installation.html>.

The latest version of this software, and related software, may be
obtained at <https://www.postgresql.org/download/>.  For more information
look at our web site located at <https://www.postgresql.org/>.
