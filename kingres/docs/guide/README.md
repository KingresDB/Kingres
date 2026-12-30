<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB user guide

This guide is for the people who install and run KingresDB. It says what to do and what to expect; where it needs the full reasoning it links to the design documents, the READMEs of the components and the work log. Nothing in it is a promise beyond what those documents and the tests support.

| Page | What it covers |
|---|---|
| [quickstart.md](quickstart.md) | One node, then three nodes, up in a few commands |
| [install.md](install.md) | Download a release and check it, install from a Debian package (Ubuntu 24.04, Debian 12 or 13), a container image or source, for PostgreSQL 18 and 19 |
| [credential-store.md](credential-store.md) | What protects the secrets that KingresDB keeps for other systems and what does not, where the key lives, rotation, deletion, restore (0.4.0) |
| [mcp.md](mcp.md) | The MCP server of `kingres-cli` for AI agents: how it is secured, how to start it, the policy flags, confirmations, the tools |
| [settings.md](settings.md) | Every setting of `kingresd` (flag, environment variable, config file key) with its default |
| [operator-guide.md](operator-guide.md) | The control plane and the console, servers, rebalance, failover and switchover, backups and the system database (and, new in 0.4.0, the managed backup and restore), ledger anchoring and the verifier, analytics, export and import of a table and of a database, query statistics, extensions, clone and snapshots of a database and of a table |
| [change-data-capture.md](change-data-capture.md) | Mirroring and migrating from PostgreSQL, MySQL, MariaDB, SQL Server, Oracle and Db2 (phase 25, released in 0.5.0): prerequisites and permissions per source, drivers, the known limits of each engine, the cutover |
| [live-transfer.md](live-transfer.md) | The live transfer of a database to another PostgreSQL server (the outgoing push) and, new in 0.5.0, from another PostgreSQL into a new database (the incoming direction), as built, with what is not built |
| [mirrors.md](mirrors.md) | Mirrors of other databases (phase 25): the write guard, the truncate setting, the operations a mirror refuses, with what is not built |
| [upgrade.md](upgrade.md) | Updating the extensions (`ALTER EXTENSION ... UPDATE`), `kingresd` and the package, from 0.2.x to 0.3.0, from 0.3.0 to 0.3.1, from 0.3.1 to 0.4.0, from 0.4.0 to 0.4.1, from 0.4.1 to 0.5.0, from 0.5.0 to 0.5.1, from 0.5.1 to 0.5.2, from 0.5.2 to 0.5.3, from 0.5.3 to 0.5.4, from 0.5.4 to 0.5.5, from 0.5.5 to 0.5.6, from 0.5.6 to 0.6.0, from 0.6.0 to 0.6.1 and the upgrade from the console |
| [kubernetes-howto.md](kubernetes-howto.md) | **Start here for Kubernetes:** the step-by-step guide for releases 0.4.x to 0.6.x: install the operator or the chart, sign in, connect applications, scale, upgrade (by hand into 0.4.0, by the operator after), remove, troubleshoot, and every value and field |
| [kubernetes.md](kubernetes.md) | KingresDB on Kubernetes (release 0.6.1), the reference: the model, what the chart alone cannot do, known limits and what is tested |
| [migrate-from-postgresql.md](migrate-from-postgresql.md) | Moving a PostgreSQL database in: what differs (no superuser, locales, the settings made at creation), the order of work, and what fails and why |
| [unique-across-groups.md](unique-across-groups.md) | A value that must be unique over a table distributed by another column (a payment reference, an e-mail): the reservation-table pattern, with the errors a client gets, the retry after a lost answer, durability and cost; no cross-group unique constraint exists |
| [limitations.md](limitations.md) | What KingresDB does not do, in release 0.6.1 |

Also useful: [../../CHANGELOG.md](../../CHANGELOG.md) (what changed), [../../README.md](../../README.md) (the state of every phase), [../architecture.md](../architecture.md) (the design), [../dev/releases.md](../dev/releases.md) (how a release is made) and [../../packaging/README.md](../../packaging/README.md) (the packages and images in full detail).

## How to read the markers

The guide describes release 0.6.1 (2026-12-31, tags `kingres-0.6.1-pg18` and `kingres-0.6.1-pg19`; REST contract 0.62.0, `kingres_shard` 0.16, `kingres_timepart` 0.6, `kingres_ledger` 0.3, `kingres_columnar` 0.2, `kingres_sketch` 1.0), checked against its code. It is the current release ([install.md](install.md) names it). The releases 0.1.0, 0.1.1 (2026-11-28), 0.2.0 (2026-11-30), 0.2.1 and 0.2.2 (both 2026-12-02), 0.2.3 (2026-12-04), 0.3.0 (2026-12-05), 0.3.1 (2026-12-07), 0.4.0 (2026-12-12), 0.4.1 (2026-12-13), 0.5.0 (2026-12-15), 0.5.1 (2026-12-16), 0.5.2 (2026-12-17), 0.5.3 and 0.5.4 (both 2026-12-19), 0.5.5 (2026-12-20), 0.5.6 (2026-12-21) and 0.6.0 (2026-12-29) are superseded. A boundary that the design leaves open carries the word **Open**. Do not rely on it in production.

## KingresDB in one page

KingresDB is a thin fork of PostgreSQL. It adds three things:

- **Sharding** (`kingres_shard`): a table is split into hash buckets that live on several servers. Every server accepts reads and writes.
- **A tamper-evident ledger** (`kingres_ledger`): ledger tables keep a hash chain, with digests that can be anchored outside the database and checked by a standalone verifier (`kingres-verify`).
- **A control plane and a console** (`kingresd`): every node serves a web console and a REST API to create or join a cluster, and to manage databases, roles, servers, rebalance, failover and the ledger.

It also ships three extensions for analytics: `kingres_sketch` (approximate aggregates), `kingres_columnar` (columnar storage) and `kingres_timepart` (time partitioning).

KingresDB is released for PostgreSQL 18 and for PostgreSQL 19, from one source. A cluster runs one major: all its servers are installed from the same branch.
