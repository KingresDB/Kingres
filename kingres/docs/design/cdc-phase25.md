<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Change data capture from other databases: design of phase 25

Status: written 2026-12-05 on the request of the project owner of the same day; the decisions D1 to D4 below are the owner's, taken before this design; the open questions
for the owner are in the section "Open points" and in the questions file of the phase (ids P25-1 and later); **nothing of it is built**. It implements the requirements of
the section "Phase 25: change data capture from other databases" of [architecture.md](../architecture.md) (to be added by the integrator from the draft that goes with this
document). What is marked **[Needs verification]** was not settled by reading the repository (or it concerns a third-party tool that is not in the repository) and names the
trial that settles it; every claim about Debezium, a database server, a JDBC driver, Java or a licence is of that kind, because none of them is in this tree, and is marked
**[G]** (general knowledge, from the writer's memory of the tools, to be checked against the version that is pinned). The contract revision is written as **0.x.0 (taken at merge)**, the
migration as **NNNN_p25_cdc**, the exclusion codes as **KX-P25-A** and the next letters, the extension versions as "none" (this phase changes no extension): the numbers are taken at the merge from the single allocation
table of the [integration plan](releases-0.3-0.4-integration.md) (section 2, "The allocation rule and the table"). Every number of a default is provisional until the measurements of
section 26.

The phase builds on the live transfer of phase 24 ([live-transfer-phase24.md](live-transfer-phase24.md), [ADR 0055](../adr/0055-a-live-transfer-is-applied-by-kingresd-through-the-router-and-the-outgoing-direction-is-pushed-first.md)), whose incoming applier it generalises; on the credential store of
phase 16 (increment 9b, [ADR 0062](../adr/0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md)) and its use in [backup-restore-phase22.md](backup-restore-phase22.md); on the package set rules of phase 16 and
phase 19 ([ADR 0042](../adr/0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md), [ADR 0045](../adr/0045-every-server-of-a-cluster-has-the-same-package-set-and-a-difference-is-an-alert.md), [ADR 0046](../adr/0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md)); on the task engine and the scheduler of
the manager leader. It does not change PostgreSQL ([ADR 0001](../adr/0001-thin-fork-with-extensions.md)) and **does not change any extension**.

## Owner decisions of 2026-12-05

| Id | Decision | Where it applies |
|---|---|---|
| D1 | **Architecture.** A common change-event format (CCE) between source adapters and one applier in `kingresd`. The applier is the incoming applier of phase 24 (method M2: `kingresd` reads the change stream and writes through ordinary sessions, so the router of `kingres_shard` routes; exactly once by writing the source position in the same transaction as the changes, with the fence of rule R9), generalised to take the CCE and to run as a **permanent mirror** | sections 4, 5, 6 |
| D2 | **PostgreSQL as a source stays native**: phase 24's logical-decoding reader in `kingresd`, with no JVM | sections 4, 7 |
| D3 | **MySQL and MariaDB, SQL Server, Oracle and DB2 come through Debezium** (Apache 2.0), in an **optional package** separate from the main package (it brings a JVM). One adapter for the four. The JVM is only in the optional package. Oracle's and DB2's JDBC drivers cannot be shipped (their licences) and are added by the user; the Microsoft SQL Server JDBC driver is MIT; MySQL's driver licence against AGPL must be checked; a native MySQL connector can replace Debezium for MySQL later because the event format is common | sections 8, 9, 12, 13 |
| D4 | **Nothing in the core of PostgreSQL**: everything is in `kingresd` and the optional package; no core patch (and, by this design, no change of an extension) | all |
| Est. | The owner was given these estimates (not commitments): the applier generalised and the mirror mode 2 to 3 weeks; the Debezium runner (a small Java program around Debezium Engine that sends batches to `kingresd`, because the stock HTTP sink sends one event per request) 3 to 4 weeks; snapshots 1 to 2 weeks; MySQL 2, SQL Server 2, Oracle 3 to 4, DB2 3 weeks; packaging 2 to 3 weeks; console, REST and CLI 3 to 4 weeks; about 5 to 6 months in all. Section 27 puts them against the build order and says what this design changes in them | section 27 |

**What the choices cost, said plainly.**

- **A JVM and a second process family.** D3 brings Java into a product that has none: a JRE on every server that can become the leader (the leader moves, so every server needs the package, section 13), a new
  build toolchain on the developer's machine (a JDK and a dependency lock, section 13), a new source of security fixes (the JRE, Debezium and the drivers) and a new thing to supervise. The design keeps it
  to one sandboxed, socket-activated process per running mirror that holds the source's credentials only in memory and writes nothing outside its own state directory.
- **The product writes nothing to a source unless acknowledged by name** (a PostgreSQL logical message, a signal table, Oracle's own flush table: question P25-10).
- **A mirror target must be durable** (`sync` or `syncApply`), because an acknowledged transaction that a failover of another group loses would leave a position that claims rows that are gone (C19, question P25-12).
- **Debezium is at-least-once and its offsets are not trusted.** The position that decides what is applied is the one the applier commits in its own transaction (rule C3); the runner's offsets are a hint
  that is never read for a decision, and the runner is started from the committed position every time. The price is that the runner cannot use the options that make Debezium "remember" for itself
  (for example `snapshot.mode=when_needed`, which would re-snapshot silently): they are forbidden (rule C9).
- **Only PostgreSQL has a slot that holds the log for the reader.** For MySQL, MariaDB, SQL Server, Oracle and DB2 the source deletes its log by its own rules (binlog expiry, the CDC cleanup job, archived-log deletion, ASN pruning) whether or not the mirror has read it. A mirror that
  is paused or slow for longer than the source keeps its log is lost, and the design makes that loud, never silent, and offers a new snapshot (section 11). It cannot prevent it.
- **A read-only mirror cannot be made read-only for a database superuser.** PostgreSQL gives no way to bind a superuser without a patch of the core, which D4 excludes. The design binds every other role by the
  privileges of PostgreSQL itself, adds a guard that fires for them, **detects** a bypass by a superuser, and says so before a mirror is started (section 6, rule C6, question P25-5).
- **Debezium's snapshot has two forms and only one writes nothing to the source.** The incremental (watermark) snapshot needs, for most connectors, a signal table that the mirror's source user writes to; a blocking initial snapshot needs the
  source's log to be kept for as long as the copy lasts. The design says per connector which one is available and never creates the table by itself (section 7, rule C10).
- **Re-snapshot of a table empties it first** in the first version (the table is not readable while it is reloaded); a refresh in place that keeps it readable is a later increment (section 6, question P25-8).
- **No Kubernetes in the first release**, for the reason phase 24 gives for its own direction (the source must admit the addresses of the servers, which change at every recreation of a pod): section 22.
- **Depends on the gating trials of phase 24.** The applier writes as a role of its own through the router, which is trial V4 of phase 24, and must reach the throughput of its trial S1: if they fail, this phase waits as phase 24's incoming direction waits
  (decision T-j, R-P24-3). Section 27 says what can still ship (nothing that writes through the router).

## Sources read

| Source | What it settled |
|---|---|
| `kingres/docs/design/live-transfer-phase24.md` (all sections; the rules R1 to R18, the facts P1 to P13 and K1 to K25, the applier of section 11, the tasks of section 10, the exclusion rows of section 15, the build order of section 23), `adr/0055` | The applier, the progress row and fence (R9), the restore epoch, the shape checks (section 13), the slots and their limits (R8, R18), the credential and egress rules (R3, R4), the gating trials V4 and S1, the container refusal (section 12) |
| `kingres/docs/design/releases-0.3-0.4-integration.md` (sections 2, 3.3, 3.6, 3.7, 4, 5, 6) and `adr/0057` to `0062` | The allocation rule for numbers, the one exclusion matrix, the barrier gate, the credential store, the packaging order, the state of the releases |
| `kingres/docs/design/backup-restore-phase22.md` (section on the restore epoch, line 1015; the rows against live transfers, line 443), `kingres/docs/design/build-options-phase16.md`, `adr/0042`, `0045`, `0046` | The restore epoch, the optional package rules, the package set and its alert |
| `kingres/README.md`, `kingres/CHANGELOG.md`, `kingres/docs/dev/releases.md` | 0.2.2 and 0.2.3 are published; the section `[Unreleased]` of the changelog names the 0.3.0 content (contract 0.41.0, migrations 0048 and 0049); the release process and the maintenance branches |
| `kingres/control-plane/internal/secretstore/*.go`, `internal/ledgeranchor/egress.go`, `internal/helperclient/client.go`, `internal/scheduler/scheduler.go`, `internal/task/task.go`, `internal/ops/packages.go`, `control-plane/DEPENDENCIES.md`, `go.mod` | What the credential store holds today and its gate, the egress rule, the socket protocol of the root helper, the leader's jobs, the exclusion codes, the package state call, the dependency policy |
| `kingres/packaging/deb/kingres.service`, `kingres-upgrade.socket`, `kingres-upgrade@.service`, `kingres/packaging/rpm`, `kingres/packaging/docker`, `kingres/packaging/build` | The sandbox of the service, the socket-activated helper that is the pattern for the runner, the package builds |
| `src/backend/commands/trigger.c`, `src/backend/replication/pgoutput/pgoutput.c`, `src/include/catalog/pg_proc.dat`, `src/include/replication/logicalproto.h`, `contrib/kingres_shard/src/fanout.c`, `node_conn.c`, `forward_auth.c` | When a trigger fires by replication role, the logical messages and their decoding, the node connections of the router and what it forwards |

## Contents

1. Scope, decisions, what the phase does not do
2. Facts checked
3. The rules: mechanism and test
4. The common change-event format (CCE)
5. The generalised applier
6. The permanent mirror
7. Snapshots: the initial copy without gaps or duplicates
8. The Debezium runner
9. The connectors: prerequisites, privileges, versions, limits, preflight
10. Type mapping
11. Source log retention and the loud stop
12. Licences
13. Packaging and process
14. Pieces and data model
15. Settings
16. REST contract draft
17. Internal API
18. Tasks and the keeper
19. Console
20. kingres-cli
21. Alerts, metrics, audit, roles
22. Cluster operations and the exclusion matrix
23. Upgrade and compatibility
24. Failure modes
25. Test plan
26. Measurement plan and the throughput gate
27. Build order
28. Open points
29. Differences from the requirements and the architecture

## 1. Scope, decisions, what the phase does not do

**What it delivers.** A **mirror** is a permanent, one-way copy of chosen tables of one other database into a database of the cluster, kept current while the source stays in use. An administrator defines a **source**
(a connection of one of six kinds: PostgreSQL, MySQL, MariaDB, SQL Server, Oracle, DB2), runs a **preflight**, chooses the tables and the target of each (distributed, reference or local, as phase 24's distribution proposal suggests), and
starts the mirror. It brings the old data over completely, then mirrors every change of the source online, as one cluster transaction per source transaction, until an administrator stops it. The mirrored tables are read-only for every
role but the applier. Everything is off until `cdc.enabled` is switched on (rule C1), managed in the console, with a command set in `kingres-cli`.

| Source | Reader | JVM | Release (proposal, question P25-1) |
|---|---|---|---|
| PostgreSQL 15 to 19 | native, in `kingresd` (phase 24's reader, generalised) | no | first |
| MySQL 8.0 and 8.4 (and later innovation releases as tested), MariaDB 10.6 to 11.8 | Debezium in the optional package | yes | first, after the runner exists |
| SQL Server 2017 to 2025 (Standard, Enterprise, Developer; not Express) | Debezium | yes | after MySQL |
| Oracle 19c, 21c, 23ai (LogMiner; CDB/PDB and non-CDB) | Debezium | yes | after SQL Server |
| DB2 LUW 11.5 and later (SQL Replication, ASN) | Debezium | yes | last |

The supported versions are a **proposal** of the writer and each is **[Needs verification]** by the connector trial of section 9 (the versions that the pinned Debezium line declares tested **[G]**, and the ones the developer machine can run).

**Decisions it implements.** D1 to D4 above; and, from phase 24, the ones this phase inherits and does not reopen: **T-d** (a structure change on the source is detected, the mirror of that table stops and reports, nothing is applied automatically),
the tables-without-a-key rule (**refused, or declared append-only with an acknowledgement**, section 13 of phase 24), **T-j and R-P24-3** (the bound is not weakened: if the router does not carry a role, nothing of this phase that
writes waits for another way), the restore epoch (R9), the container refusal, and the rule that credentials of other systems go through the shared credential store.

**What it does not do.**

- It does not reopen phase 15: `postgres_fdw` and `dblink` stay refused. A mirror is a task of an administrator with connections made by `kingresd` and by its runner; no SQL of any role can make the cluster connect anywhere (rule C2).
- It is **one-way**. It never writes to a source **unless the owner allows it (question P25-10); until it is answered every such write is refused unless the request acknowledges it by name**. Two-way replication and conflict handling are not in scope. The only things it may write on a source are named in section 7 and 9, are off by default and need an acknowledgement:
  a **logical message** (PostgreSQL; WAL only, no table) and, for a Debezium source that has no read-only incremental snapshot, rows of **one signal table that the source's administrator created**, and, for Oracle, the **flush table that the connector makes and fills in its own schema** (there is no read-only alternative for Oracle).
- It does not carry structure changes, roles, grants, views, functions, triggers, sequences, indexes other than the primary key (and the unique keys of PostgreSQL sources), large objects or the ledger history; a mirrored table that must be a ledger table is refused (ADR 0028 carries ledger tables as data only at a transfer's end).
- It does not apply a DDL of the source to the target, ever, and it never runs the text of a DDL event (it is displayed, escaped, and bounded).
- It does not give a global snapshot: the mirror is consistent per source transaction (one cluster transaction, atomic across groups through the router's two-phase commit), but a reader of several groups may see a state between two of
  them ([ADR 0009](../adr/0009-two-phase-commit-no-global-snapshot.md)); phase 8 may improve that and is not relied on.
- It is not a backup. A mirror is a copy of the source's rows with the source's mistakes; it keeps no history; a restore of the target is governed by phase 22 and the restore epoch (section 22).
- It does not support Kubernetes in the first release (section 22), cloud-managed sources beyond what the preflight can read (question P25-9), tables without a key beyond the two ways above, or sources whose kind is not in the table.
- It offers **no cutover** (a mirror that becomes a migration) in the first release; the design leaves the hook (section 6, question P25-7).

**What this narrows from the owner's request.** The owner asked for "a driver for another database" and a live stream with the old data first. This design delivers that for six kinds with these narrowings, said before anything else: tables need a primary key (or are append-only);
types that cannot be carried unchanged are refused or acknowledged one by one (section 10); a structure change stops that table until an administrator re-snapshots it; a source whose log is lost needs a new snapshot; the first version reloads a table in place when it is re-snapshotted;
DB2, Oracle and the drivers of both need the user's own driver files and, for DB2 and Oracle, set-up on the source that the product cannot do for the user (section 9).

## 2. Facts checked

Paths are below `kingres/` unless they begin with `src/` or `contrib/`. Facts about phase 24 are facts about a **design** (nothing of phase 24 is built: F1); where this design relies on a fact of phase 24
that phase 24 itself took from the code, the id of that fact in [live-transfer-phase24.md](live-transfer-phase24.md) is named and the line of the code is the one that document gives; the three that decide this design were re-read here (F9, F10, F11).

### The repository

| # | Statement | Source |
|---|---|---|
| F1 | **Nothing of phase 24 is built.** The packages `internal/livetransfer`, `internal/pgoutput` and `internal/transferconn` do not exist in `control-plane/internal`; the last migration is `0049_warmup.sql`, the last contract revision is 0.41.0 (the 0.3.0 content: phases 16, 19, 20 and 21 are in), the last exclusion code is `KX012` of phase 20 as planned by the integration plan. So the CCE and the generalised applier are **designed together with phase 24's applier and should be built as one** (section 27, step 2): the applier of phase 24 is written against the CCE from the start, and phase 25 adds what is not in phase 24 | `control-plane/internal/` (directory listing), `control-plane/internal/sysdb/migrations/`, `api/openapi.yaml:4` |
| F2 | The service runs as the user `kingres`, may write only below `/var/lib/kingres`, has an empty capability set and `NoNewPrivileges`, is limited to `AF_UNIX AF_INET AF_INET6`, and has **no IP address filter** (`IPAddressDeny` is not set), so the only brake on where `kingresd` connects is the egress rule in code | `packaging/deb/kingres.service:35, 81, 90, 91, 103, 110` |
| F3 | There is a **pattern for a process that `kingresd` can start without any privilege**: a root-owned socket unit (`SocketGroup=kingres`, `SocketMode=0660`, `Accept=yes`) starts one process of `kingres-upgrade@.service` per connection (`RefuseManualStart=yes`); the unprivileged service connects and the request is one framed message (a 4 byte big-endian length and JSON, at most 256 KiB, the package files as descriptors) | `packaging/deb/kingres-upgrade.socket:24, 25, 29`; `packaging/deb/kingres-upgrade@.service:50, 54`; `control-plane/internal/helperclient/client.go:1-10, 19-24` |
| F4 | The credential store (`internal/secretstore`) exists: a directory of mode 0700 with a key file `store.key` (HKDF), one sealed file per id with a generation, a tuple that binds the secret to what it is for (the authenticated data), `Stage`, `Promote`, `Active`, `Delete`, and a slot that travels between servers over the mutual-TLS internal API. It was built for the LDAP bind password; **its gate `StoredPasswordAvailable()` is false in 0.3.0** and the owner decided (ADR 0062) that the stored bind password is held out of 0.3.0 and planned for 0.3.1, with the code kept. So **this phase may use the store only after the gate is open for other secret kinds**, which needs a change that ADR 0062 does not make (the gate names the bind password), and it adds its own secret kind and tuple | `control-plane/internal/secretstore/store.go:20-64, 313-430`, `transfer.go:12-40`, `gate.go:11-24`; `docs/adr/0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md` (Decision 1 and 5) |
| F5 | The leader's periodic work is a `scheduler.Job` added with `Add`; a pass that returns `ErrDeposed` ends the leadership | `control-plane/internal/scheduler/scheduler.go:47, 58, 154` |
| F6 | An exclusion code is `KX` and three digits (`IsExclusionCode`); the integration plan allocates `KX020` and `KX021` to phase 24 and keeps `KX022` to `KX029` spare | `control-plane/internal/task/task.go:171-180`; `docs/design/releases-0.3-0.4-integration.md` section 2.3 |
| F7 | The outgoing-connection rule of the anchors (`Egress`) refuses a name that resolves to a loopback, link-local, unspecified or multicast address and connects to the address it checked; phase 24 makes a stricter form (R3) that also refuses an address of the cluster; neither exists for a process other than `kingresd` | `control-plane/internal/ledgeranchor/egress.go:17-40, 79`; phase 24 rule R3 |
| F8 | The Go dependency policy: the standard library first; MIT, BSD and Apache-2.0 accepted, GPL and AGPL not; `pgx` v5.13.0 is the PostgreSQL driver, and replication commands over it are phase 24's trial V6 | `control-plane/DEPENDENCIES.md:3-6`, `control-plane/go.mod:6`; phase 24 section 5 |
| F9 | The router refuses a write that spans nodes while `session_replication_role` is not `origin`, because **the session's value is not sent to the other nodes**: "a remote session has the default role". **So a session setting does not travel to the nodes**: a guard that depends on a setting of the writing session cannot work on the nodes where the row is written; only what travels (the role of the connection) can be used | `contrib/kingres_shard/src/fanout.c:316-322` (and 316-341); phase 24 K3 |
| F10 | The router opens its connections to the other nodes **as the current user** (`GetUserId()`) and the receiving node proves the **session user** (`GetSessionUserId()`) of the forwarded session; whether a `SET ROLE` of the service role is carried is phase 24's trial V4 and is not settled | `contrib/kingres_shard/src/node_conn.c:975-985`, `forward_auth.c:228-240`; phase 24 R11, V4 |
| F11 | The progress row, the fence, the term, the restore epoch and the check of the slot against the row are phase 24's rule R9; the applier's statement forms (batched `unnest` with typed parameters, `OVERRIDING SYSTEM VALUE`, order of statements, `applyGroupTx`) are phase 24 section 11; the throughput gate is S1 (2,000 transactions a second of three row changes, half of them across two groups; 50 MB a second per table in a routed `COPY`) | `docs/design/live-transfer-phase24.md` lines 233, 640-658, 300-303 |
| F12 | The restore epoch is a counter `restoreEpoch` in `cluster_setting`, raised by every cluster and instance restore, that phase 24's keeper records and compares; phase 22 refuses a restore while a transfer is active unless `endTransfers` | `docs/design/backup-restore-phase22.md:443, 1015` |
| F13 | The package state of every server is read by the internal call `POST /host/facts` and compared by a job of the leader (`packageSetDiffers`); an optional package is an installed package that the state lists | `control-plane/internal/ops/packages.go:19-60` |
| F14 | The optional packages are the same version and revision as the main package, depend on it at that exact version, and are installed with it as one set by the helper (ADR 0042, 0046); **in 0.3.0 the package split is not built** (phase 16 scope of 2026-12-03: one package; `packages.manifest` and `split-packages.sh` exist as scripts) | `docs/adr/0042-*.md` (Decision 2 and 4), `docs/adr/0046-*.md` (Decision 1 to 3), `docs/design/build-options-phase16.md:23-27`, `packaging/build/split-packages.sh` |
| F15 | The integration plan fixes: the allocation rule (section 2.1), that the credential store is built in phase 16 increment 9b for phases 16, 22 and 24 (section 3.6), the barrier gate (section 3.3), the one exclusion matrix (section 4), and that 0.4.0 carries phases 22, 23, 24 and 17 (ADR 0058). The release of phase 25 is not decided | `docs/design/releases-0.3-0.4-integration.md` sections 2.1, 3.3, 3.6, 4; `docs/adr/0058-*.md` |
| F16 | The extension that holds the router is not changed by this design; the only SQL objects it adds to a user database are ordinary objects made by the service role (a schema, a table, a function, triggers, grants) | by construction (this design); `extguard` is the check that a superuser session of the service role must pass before it uses a schema whose owner is not trusted: `control-plane/internal/extguard/extguard.go` |

### PostgreSQL (18.7 in this tree)

| # | Statement | Source |
|---|---|---|
| P1 | A trigger fires by the **session's replication role**: with `session_replication_role = replica` a trigger whose `tgenabled` is `O` (origin, the default) or `D` does **not** fire; with `origin` or `local` a trigger whose `tgenabled` is `R` or `D` does not fire; an `ENABLE ALWAYS` trigger (`A`) fires in both. Every row-level trigger of a table fires for every writer except a superuser or the owner who disables it (`ALTER TABLE ... DISABLE TRIGGER`, which needs ownership) or switches the role to `replica` | `src/backend/commands/trigger.c:3498-3520`, `src/include/catalog/pg_trigger.h:45` |
| P2 | `pg_logical_emit_message(transactional bool, prefix text, content text|bytea, flush bool)` exists in the 18 catalog; it writes a **WAL record only** (no table), has no restriction in the catalog row (a default `EXECUTE` for `PUBLIC` is **[Needs verification]** trial X8), and `pgoutput` delivers it as a message when the client passes the option `messages`, at its own position for a non-transactional message and inside its transaction for a transactional one | `src/include/catalog/pg_proc.dat:11546-11553`, `src/backend/replication/pgoutput/pgoutput.c:367, 1722-1755` |
| P3 | `pgoutput` protocol version 1 delivers whole committed transactions; version 2 adds streaming of large transactions in progress; 3 two-phase; 4 parallel apply | `src/include/replication/logicalproto.h:40-43` |
| P4 | A table's privileges are checked for the connection's current user on the node that runs the statement; the owner of a table has all privileges by default and may revoke them from itself; a superuser is not checked. **A member of `pg_write_all_data` is allowed INSERT, UPDATE and DELETE on every table whatever the ACL says** (`src/backend/catalog/aclchk.c:3389-3392`); trial X12 confirms the same on 19 and the other write paths (`COPY`, `MERGE`). | `src/backend/catalog/aclchk.c` (documented behaviour) |

### Third-party tools: general knowledge, none of it is in the repository

All of the following is **[G]** and **[Needs verification]** by the trial named in section 8, 9 or 12; the table lists the claims that the design rests on so that a reviewer can check them against the pinned version. The version numbers are the writer's memory
of the releases around the knowledge cut-off and are not authoritative.

| # | Claim | Trial |
|---|---|---|
| G1 | **Debezium** is an Apache-2.0 project (Red Hat origin, now a Commonhaus Foundation project) with connectors for MySQL, MariaDB, SQL Server, Oracle, Db2, PostgreSQL and others; its **embedded engine** (`io.debezium.engine.DebeziumEngine`, module `debezium-embedded`) runs one connector in a JVM and delivers `ChangeEvent`s in batches to a `ChangeConsumer`, with `RecordCommitter.markProcessed` and `markBatchFinished`; its **Debezium Server** (Quarkus) runs connectors with fixed sinks (Kafka, Pulsar, Kinesis, HTTP, ...) | J1, R1 |
| G2 | The 2.x line runs on Java 11 or later and the **3.x line requires Java 17 or later** (3.0 was released in 2024 and moved the baseline), newer 3.x lines being built and tested with Java 21; whether a 4.x line exists and what its baseline is **was not known to the writer** and the line is pinned at build step 0 (section 8) | R2 |
| G3 | Debezium delivers **at least once**: after a restart a connector replays from its last committed offset, so events after that offset may be delivered again; offsets are stored by an `OffsetBackingStore` (Kafka topic, file, memory, or a class of one's own) and, for the connectors that need it, the history of the schema by a `SchemaHistory` (Kafka, file, memory) | R3 |
| G4 | **Snapshot modes** of the 2.x/3.x connectors include `initial`, `initial_only`, `schema_only` (or `no_data`), `never`, `when_needed`, `recovery` (or `schema_only_recovery`), `configuration_based`, `custom`; the names changed between lines. `when_needed` takes a new snapshot by itself when the stored offset is no longer available | R4 |
| G5 | **Incremental snapshots** (the DBLog watermark method) are started by a **signal** (`execute-snapshot` with a list of tables and optional chunk size), read the table in chunks of `incremental.snapshot.chunk.size` rows ordered by key, and close each chunk with a **low and a high watermark**; in the default mode the watermarks are rows written to a **signal table in the source** (`signal.data.collection`); some connectors have a **read-only** mode that needs no write (MySQL with GTID is the documented one; SQL Server, PostgreSQL and Oracle read-only support was added in some 2.x/3.x lines **[G, unsure which]**). Signals can come by channels (`source`, `kafka`, `file`, `jmx`, and custom ones through the `SignalChannelReader` interface) | R5 |
| G6 | **Transaction metadata** (`provide.transaction.metadata=true`) makes a connector emit `BEGIN` and `END` events (the `END` carries the number of events, per table) and a `transaction` block (id, total order, data collection order) in each change event; the supported connectors include MySQL, SQL Server, Oracle, Db2 and PostgreSQL | R6 |
| G7 | The connectors' **JDBC drivers**: MySQL Connector/J (GPL-2.0 with the Universal FOSS Exception), MariaDB Connector/J (LGPL-2.1), Microsoft JDBC Driver for SQL Server (MIT), Oracle `ojdbc` (Oracle licence terms; the Maven Central builds of recent lines carry the Oracle Free Use Terms and Conditions, which may allow redistribution), IBM `jcc` (IBM licence, not redistributable); the binlog reader of MySQL and MariaDB is a separate library (`mysql-binlog-connector-java`, Apache-2.0) | L1 to L6 |
| G8 | The **per-connector source requirements** of section 9 (binlog format and row image, GTID, CDC on SQL Server and the Agent, ARCHIVELOG and supplemental logging, ASN) are the documented ones of the connectors and the databases | trials X1 to X4 and X6 |
| G9 | The **JVM** distributions: OpenJDK builds are GPL-2.0 with the Classpath Exception; the Linux distributions of the product's platforms carry OpenJDK 17 and 21 in their repositories (the exact packages per platform are checked at build step 0) | L7, P6 |

### Consequences of the facts that decide the design

1. **A guard cannot rest on a setting of the writing session** (F9): the router does not send `session_replication_role`, and by the same reasoning a custom setting that the applier would set to prove itself is not sent either, so the node that writes the row would not see it. What does
   travel is the **role of the connection** (F10), so the identity of the applier is its **role**, and the guard is the privileges of PostgreSQL on that role (P4) with a trigger as a second line that tests the role, never a setting.
2. **The applier must run in the `origin` replication role** (F9: a write across groups is refused in `replica`), so the triggers of the target fire for it. A guard trigger therefore fires for the applier too and must admit it by role. A **bucket move** applies its rows in the replica
   role into standalone tables (phase 24 K7), so a trigger of kind `O` does **not** fire for it (P1) and the cluster's own movement of mirrored rows is not blocked; an `ENABLE ALWAYS` trigger would block it and is therefore **not** used.
3. **A superuser, and anyone who can `SET ROLE` to the owner of a table, cannot be bound by anything in the database** (P1, P4): the owner may disable a trigger, a superuser may do anything. The design binds the rest and **detects** the bypass (rule C6).
4. **Debezium's resume point is not a transaction boundary the applier can rely on, and for four of the five connectors the source does not remember a reader** (G3, G8): the source deletes its log by its own rules. So the applier's committed position is the only truth (C3), and retention is a risk the design must watch and report, not one it can hold off (C11).
5. **A stream that is replayed from an earlier point needs a notion of "already applied" that does not depend on the order being a single number**: GTID sets (MySQL, MariaDB) and equal commit numbers (Oracle) are not a single increasing number. Section 4 defines the position per kind with a `covered` test.
6. **The signal table of an incremental snapshot is a write to the source** (G5): the one place where a "read-only" source is not read-only, to be offered, acknowledged and never made by the product (C10).

## 3. The rules: mechanism and test

The rules are the owner's standing conditions applied to this feature and the lessons of the earlier reviews (a switch read at the moment of use, no new privilege for the service, exclusions of the system database, every bound stated with its conditions). Where a rule is phase 24's own rule applied
unchanged, it says so and does not repeat the mechanism.

| # | Rule | Mechanism | Test |
|---|---|---|---|
| C1 | **Off means nothing.** With `cdc.enabled` off there is no mirror in an active state, no job, no goroutine of the feature, no connection to a source, no connection to the runner's socket, no JVM, no slot, no publication, no statement of the feature | The switch is read from the system database **at the moment of every decision** (a request, a step, a keeper pass, a connection to be opened, the start of a runner); it is never cached, so a new leader cannot act on a stale value; an unreadable value stops new work and closes nothing. The switch cannot go off while a mirror is in an active state (409 `mirror_active`): **active is every state but `draft`, `ready`, `stopped` and `failed`, so `paused` and `broken` count**; the administrator stops or abandons each (the emergency path: `kingres-cli cdc mirror stop --all`, one confirmation, which stops every active mirror and keeps the tables) and then switches off. The keeper registers its job at start and returns at once when off; the metrics are registered only when on. **What exists while it is off, said so that "nothing" is not read wider:** the optional package's socket unit (inert: systemd listens, no process runs until a connection arrives, section 13), the sealed files of the shared credential store (shared with other features), and in a target database the objects of a **stopped** mirror that was left with its tables (the marker comment only; no guard, no progress row) | unit: every entry point answers 403 `cdc_disabled`; cluster test: off, then no connection to the socket, no `java` process, no goroutine of the feature in a dump; the switch refuses to go off with an active mirror |
| C2 | **Connections are made by `kingresd` and by the runner as a task of an administrator, never by SQL.** No role can make the cluster connect anywhere | The code that opens a connection to a source is in `internal/cdc` and `internal/transferconn` (phase 24) for the native reader, and in the runner for the Debezium kinds; it is reached only from the tasks and the keeper. `kingresd` resolves the name of the source once, applies phase 24's stricter egress rule (R3: loopback, link-local, unspecified, multicast and any address of the cluster refused, typed or resolved) and **passes the name, not the address, to the runner** (a driver verifies the certificate against the name). The runner's own connections are limited by the **kernel**, by the unit's `IPAddressDeny` of the loopback, link-local, multicast and unspecified ranges (section 13; the private addresses of the cluster's own servers are not in it, because the package cannot know them, and are refused by the rule of `kingresd`), which is a stronger brake than `kingresd` has (F2); an optional allow-list of the administrator (`IPAddressAllow` in a drop-in) narrows it to the source's network. **A name that resolves to a different address in the runner than in `kingresd` is possible** (two lookups); the unit's filter bounds it for the ranges it lists, and the residual for a private address of a cluster server is said in the guide (section 13) | unit: the egress rule for every class of address; cluster test: a role cannot make the control plane or the runner connect anywhere (no operation takes an address except the source's test and creation); a package test that the runner cannot connect to 127.0.0.1 and to a link-local address (X10) |
| C3 | **A source transaction is applied exactly once**: after a crash, a leader change, a failover of a group, a restart of the runner, a replay by Debezium or a lost connection no transaction is applied twice or skipped | The applier writes the **position** of the source transactions it applies (section 4) in the **same cluster transaction** as the changes, in the row of the mirror in `kingres_mirror.progress`, and fences as phase 24's R9 does: the first statement locks the row (`SELECT ... FOR UPDATE`), aborts unless the term is not newer than its own and unless its expected `commit_seq` is the row's, and the last statement is a conditional `UPDATE` whose zero rows abort the transaction; a new leader raises the term in a committed transaction before it starts an applier; a deterministic error is not repeated for ever (three tries, then `paused` with the code). **After a restart the runner is started from the committed position** (token of the row) and every transaction the stream delivers is tested with the kind's `covered` function against the row; a covered transaction is skipped and counted. **The runner's own offsets are never read for a decision** (C9). **`covered` alone cannot see a source that went backwards** (after a reset of the binary log, a restore of the source, or a changed log file basename every new transaction has a lower order and would be skipped as "covered", silently). So three checks that do not depend on it: **(a) strict increase inside a session**: from the first transaction of a runner session that is not covered, every later transaction must be strictly above the previous one in the kind's order (Oracle and DB2: equal only with a new transaction id, GTID kinds: a GTID not yet in the set), else the mirror stops with `order_regressed`; **(b) the source's head**: at every start of a runner or reader and at every retention pass the observer reads the source's current head position (`pg_current_wal_flush_lsn()`, `@@gtid_executed`, `sys.fn_cdc_get_max_lsn()`, `v$database.current_scn`, the capture's own position) and it must **not be below the committed position**, else the mirror is `broken` with `source_regressed` and nothing is applied. **(c) A transaction is never advanced past what is incomplete**: the `END` event's event count must equal the events received for the selected tables, else `txn_incomplete` | unit: the applier against a model with a crash injected after every statement, a second applier at the same time, a stale term, an in-doubt two-phase commit resolved late (phase 24's tests, run on the CCE), a source whose orders restart lower (reset, restore, new basename) that must stop with `order_regressed` or `source_regressed` and never skip, with a replay generator that re-delivers any prefix of the stream before the committed position and any suffix twice; cluster test per kind: kill the runner, the leader and a group's primary in a stream of random changes, the target compared row by row with the source at the end |
| C4 | **A source transaction is never applied in part, and never in a way that another reader can take for two.** Each source transaction is one cluster transaction (or one of several consecutive ones joined into one cluster transaction, never split) | The runner and the native reader hand over whole transactions, in fragments for a large one (section 4: frames with `final`); `kingresd` spools the fragments (phase 24's spool) and applies the transaction only when `final` arrived. A transaction above `cdc.maxTransactionBytes` (default 8 GiB, as phase 24's) stops the mirror with `transaction_too_large` before it applies anything. **When a table becomes blocked (C8, an anomaly) the default is that the whole mirror pauses** at the boundary before the transaction that touches it (`onBlockedTable = pause`, state `paused` with the code `table_blocked`, nothing of that transaction applied): the administrator excludes the table, or re-snapshots it, or chooses `onBlockedTable = skip`. Only with `skip` (the owner's decision, question P25-11; until it is answered the default is `pause`) are the events of a blocked table skipped inside a transaction that touches other tables, which is the **one case where a source transaction is applied in part**; it is counted per table (`skipped_events`), shown, and the mirror is `degraded` (section 6). **A table that skipped events is never resumed without a re-snapshot** (section 6, `retry`) | unit: a fragmented transaction cut at every frame; cluster test: a transaction that touches two groups and a blocked table |
| C5 | **Order is the commit order of the source**, per kind | The runner emits transactions at their end (the `END` event, G6) in the order the connector produced them; the order of each kind is defined in section 4 and checked by the applier on every transaction (C3). Updates of one key are therefore applied in the source's order, **and a merged statement never holds one key twice** (rule E12) | the order test of phase 24's V7 on the CCE; a source test with concurrent writers on the same keys per kind; the same key in 2, 3 and 100 consecutive transactions of one group (test 28 of phase 24, run on the CCE) |
| C6 | **Mirrored tables are read-only for every role but the applier, with one exception that is said: a superuser, or a role that can become the owner, can still write, and is detected** | Per mirrored table: the owner is a **NOLOGIN role `kingres_mirror_<id>`** that nobody is a member of; `INSERT`, `UPDATE`, `DELETE` and `TRUNCATE` are revoked from `PUBLIC` and from the owner itself; a **dedicated role `kingres_mirror_apply_<id>`** holds the write privileges and nothing else and is granted to the service role so that it may `SET ROLE` to it (phase 24's V4). **It must be able to log in, without a password**: the router opens its connections to the other nodes as the current user (`node_conn.c:980, 1018`) and the receiving backend refuses a role without `rolcanlogin` (`src/backend/utils/init/miscinit.c:855`; only background workers may bypass it), so a `NOLOGIN` role could not write on any node but the coordinating one. The role is `LOGIN`, has **no password and no password verifier** (so it cannot be used from a client), `CONNECTION LIMIT` as the applier needs, and is admitted only on the connections of the cluster's own nodes: by the node rules of `pg_hba.conf` if they already admit any role from a node address with the certificate (**[Needs verification]** V4 and X11 settle it), else by one rule limited to the node addresses that the product adds at the start of the mirror by the same path as the network settings (a **reload** of each instance, never a restart; shown in the preview of the start request, removed at the stop) (C18). The owner role `kingres_mirror_<id>` stays `NOLOGIN` and nobody is a member; a **trigger of kind `O`** on the table (BEFORE INSERT, UPDATE, DELETE per row, and BEFORE TRUNCATE per statement) calls `kingres_mirror.guard()` which raises `42501` (insufficient_privilege) unless `current_user` is the applier role. The trigger is **not** `ENABLE ALWAYS` (consequence 2), so it does not fire in the replica role and a bucket move or a subscription of the cluster still moves rows. The router's own sessions need no exception: a bucket move, a rebalance and the online table operations write as the service role (a superuser) or in the replica role, which is how they work today; the trial X11 shows it on a table with the guard. The **keeper audits the guard** every pass (`cdc.guardAuditSeconds`, default 60): per table the owner, the privileges (`relacl`), the trigger's presence, kind and `tgenabled`, the function's owner and body digest, and the members of the owner and applier roles, **the membership of `pg_write_all_data`** (a member is allowed INSERT, UPDATE and DELETE whatever the table's ACL says: `src/backend/catalog/aclchk.c:3389-3392`, so only the trigger stops such a member) **and the grants of `SET` on the parameter `session_replication_role`** (a role that holds it can switch the trigger off for a write that stays on one group; PostgreSQL 15 and later **[G]**), **the table's OID recorded at creation** (a `DROP TABLE` by the table's owner, the schema's owner or a superuser followed by an ordinary table of the same name would leave a writable look-alike: a missing or different OID is `mirrorGuardBroken`), and **its presence on every node that holds a partition or the table** (a server added later needs the roles, the schema, the function and the trigger before a bucket lands on it: the audit counts a node without them as broken, and the keeper's repair task makes them), and raises `mirrorGuardBroken` (critical) naming the table and the difference; a table whose guard was removed is **not** repaired by itself (nothing changes by itself; the administrator repairs it with `repairCdcMirrorGuard`), unless `cdc.guardRepair` is switched on. A **drift check** (section 6) finds a changed row even when the guard was bypassed. **The console and the guide say "bound" only for what X11 and X13 have shown**: until they pass, the text says that the guard is designed and not yet shown on distributed tables, and the claim is limited to **writes** (a table can still be dropped and replaced by someone who owns it or its schema; that is detected, not prevented) | unit: the grants and the trigger statements; cluster test: every role kind (owner, `kingres_admin`'s database role, a role with `ALL`, a role that is a member of `pg_write_all_data`, the service role's other sessions) is refused on `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, `COPY FROM`, `MERGE` and `INSERT ... ON CONFLICT`; a superuser's write succeeds and is seen by the next audit and by the drift check; a bucket move, a rebalance and a failover on a guarded table keep the guard and the rows; the guard on both majors |
| C7 | **Data arrives unchanged, or the mirror stops loudly; never silently** | The types of every column are mapped by one table per kind (section 10) with three outcomes: **carried** (a lossless mapping), **acknowledged** (a mapping that can change a value: the request must name the item, section 10), **refused** (the table cannot be mirrored). Every connection that reads data is set to fixed formats (the time zone UTC, ISO dates, full precision floats) and the runner's JVM runs in UTC (`-Duser.timezone=UTC`); at the start of every runner session the **canary** runs: the runner reads literals of every type of the mapping that the source's tables use (`SELECT` of a constant, nothing is written) and the result must equal the expected text of the mapping, else the mirror is not started (`conversion_selftest_failed`). The target's encoding must be UTF8 (`encoding_not_utf8` otherwise). A value that the mapping cannot represent at run time (a date PostgreSQL cannot hold, a string with a NUL, a number outside the target's range) stops the mirror with the table and the column named, never the value | unit: the mapping table for every type of every kind against golden values; cluster test per kind: a table of every type with edge values (minimum, maximum, zero dates, NaN, negative zero, very long strings, every non-ASCII plane), compared with the source by the checksum of the canonical text |
| C8 | **A structure change on the source stops the mirror of that table, loudly, and applies nothing** (phase 24's T-d) | Each data event carries the table's structure as the runner read it (section 4: a list of column descriptors and a digest). `kingresd` compares the **descriptor list**, not only the digest (so a change of the runner's own digest algorithm is harmless), with the one stored for the table at the preflight or at its last re-snapshot. **The descriptor of an event is not enough for every kind**: SQL Server's capture instance keeps the columns it had when it was made, and Oracle's online catalog strategy and Db2's capture do not report every change, so a column added at the source may never show in an event. `kingresd` therefore also **polls the live structure** of the selected tables through the source's **observer** (section 18: for the Debezium kinds a short-lived second runner session of the same sandbox and the same credentials that reads the source's own catalog, read only, and exists so that the poll goes on while the mirror is `paused` and its streaming runner is disconnected; for PostgreSQL the native reader's own connection; `kingresd` has no Go client for the other databases and the Go dependency policy would not accept most of them), every `cdc.structurePollSeconds` (default 60 while streaming, `cdc.retentionPassSeconds` while paused) and at every start of a runner and compares it with the stored list; a difference there is handled as a difference in an event, and the events applied between the change and the poll were applied under the old descriptor, so the table is blocked and only a re-snapshot brings it back (section 24). A difference **blocks** that table at that position (the position is recorded as `blocked_at`), skips its events from then on (C4), raises `cdcStructureChanged` and shows the old and the new list; the mirror pauses (`onBlockedTable = pause`, C4) or, with `skip`, the other tables go on. The administrator can **re-snapshot** the table (after the table of the target has been made to fit, by the administrator or by the re-snapshot's own drop and create) or **exclude** it. A DDL event's text is displayed escaped and bounded and never run | unit: the descriptor comparison for every kind of change (added, dropped, renamed, retyped, resized column, key change); cluster test: a DDL on the source during a stream, per kind |
| C9 | **The runner is never the source of truth, and Debezium never decides by itself** | `kingresd` builds the connector's properties from the mirror record by a **closed list** (section 8, "The properties"); an administrator cannot pass a free property. The runner is started from the committed position (the token of the progress row) with an in-memory offset store seeded with it, and the engine's own flush is ignored. **Forbidden**: `snapshot.mode=when_needed` and any mode that snapshots by itself when a position is missing (the runner would hide a lost log), `snapshot.mode=initial` for a mirror that has a committed position, a heartbeat action that writes to the source, any property that points the runner at a file, a URL or a class outside the package. A position that the connector reports as no longer available is `position_lost` (C11); it is never turned into a snapshot by the runner. The schema history is a cache that the runner may rebuild (section 8) and is never the source of the structure the applier uses | unit: the property builder refuses every forbidden property and every unknown one; cluster test: delete the runner's state directory and the stream resumes or stops loudly, never skips; a source whose log was purged is `position_lost` |
| C10 | **The initial copy has no gaps and no duplicates, and nothing is written to a source unless the administrator acknowledged it** | Section 7: tables are copied by an initial snapshot (a consistent point, the stream starts at it) or by an **incremental snapshot** (chunks between watermarks, the stream goes on). The applier applies a snapshot row as an **upsert by key** and the table's other events as upserts while the table is `snapshotting`; strict mode (E3) applies only to transactions above the table's `mirrored_at` (section 7). The watermark channel is the one that writes nothing to the source (a position read or, for PostgreSQL, a logical message that writes WAL only, acknowledged as `source_log_message`); a connector that needs a signal table is refused unless the request names `signal_table_writes:<table>`, and Oracle's own flush table needs `connector_writes:oracle`; the product **never creates** that table or any object on a source | cluster test per kind: a table under write load copied incrementally, with every chunk boundary hit by an update, a delete and an insert of a key of the chunk, compared at the end; the source's statement log shows nothing but the allowed set (X9) |
| C11 | **Source log retention: never silent** | Section 11. At the preflight and at every pass the retention of the source is read by the source's **observer** (section 18; also while the mirror is `paused`; with no reading the headroom is shown as "unknown since T" and `cdcRetentionRisk` is raised as a warning) (the setting, and what the log still holds); the **headroom** (the age of the committed position against the retention) is a metric and alerts when less than 50 percent, and again when less than 20 percent, of the retention is left; a runner that cannot find its position stops the mirror with `position_lost` (state `broken`), raises `cdcRetentionLost` (critical) and offers a **new snapshot**; nothing resumes from a later position by itself | unit: the headroom arithmetic; cluster test per kind: pause a mirror until the source purges its log, resume: `position_lost` and no change of the target |
| C12 | **Credentials for the source are stored encrypted, never shown again, never logged, and never reach a disk of the runner** | The password, the client key and the certificates of a source go through the **shared credential store** (F4), with the secret kinds of this phase, **bound to the destination as phase 16 binds its secret to its tuple**: the authenticated tuple holds `kind, host, port, user, database, container, instance`, so a stolen administrator session that changes the `host` of a source cannot make the stored password go to a machine of its own: a `PUT` that changes any of them without a new secret is 422 `secret_rebind_required`, and the test and the start decrypt only with the tuple of the stored record; `GET` returns `hasPassword`, never the value; the leader reads the secret when it starts a mirror and **sends it to the runner in the first frame over the local socket**; the runner keeps it in memory only, never in its arguments, environment, state directory or logs, and builds the connector's properties in memory (a property map is not logged); `kingresd`'s redactor covers every message that can carry a connection error (phase 24's R4, DXR-03: SQLSTATE and a mapped sentence only, never the text of the other server); the runner's own log lines are filtered by the same list of secrets before they leave the process, and the unit's log is the journal. **The drivers that the user supplies are not secrets**: their file name, size and SHA-256 are recorded (section 12) | unit: a fuzz of error texts against the redactor; cluster test: the password of a source in the process list of `java`, in `/proc/<pid>/environ`, in the state directory, in the journal, in the audit log and in the system database: nowhere. **The credential store must be usable for this kind before the phase is built** (F4, ADR 0062): a condition of the build order |
| C13 | **The runner is never root, has no new access, and lives only as long as the connection that started it** | Section 13: a socket unit and a template service, `User=kingres-cdc`, empty capability set, `NoNewPrivileges`, a file system that is read-only except its own state directory, a filter of the addresses it may reach, no access to `/var/lib/kingres`. `kingresd` starts it by **connecting to the socket** (F3), which is not a privilege, and stops it by closing the connection; the runner exits on end of file, on a missing keepalive of `kingresd` (60 s) and on its own fatal error. A drop-in of the administrator may narrow the unit, never widen it (the guide says what it may not change) | package test as the user `kingres`: the connect works, `systemctl start` is refused, the unit cannot write outside its directory, cannot read `/var/lib/kingres`, runs without a capability; the unit's analysis (`systemd-analyze security`) is recorded |
| C14 | **The cluster's own work comes first** (phase 24's R5): a mirror never holds up a failover, an upgrade, a bucket move, a rebalance or a table operation | The applier throttles while such an operation runs (`cdc.giveWay`), its statements are short transactions that the router already fails with `KS001` and repeats; the source side is not in the cluster's exclusion set. **No task of this feature is in the failover exclusion, in either direction** (the reason is phase 24's R5: a task that waits on a source the project does not control must not hold a failover); the only exclusion rows are those of section 22, and they are refusals of other operations by a mirror **record**, never an exclusion of a failover | cluster test: a failover requested during each task and each state of a mirror starts at once; a mirror under load while a rebalance, a drain, a failover and an upgrade run; none is delayed by more than one transaction of the applier |
| C15 | **Both PostgreSQL majors, from one source**; no extension changes | The code reads `server_version_num` of the target and of a PostgreSQL source; every difference between 18 and 19 is in section 23; the guard uses only objects both majors have | every test of section 25 on 18 and 19 |
| C16 | **Resources are bounded**: the runner's memory, its queue, the spool, the WAL a PostgreSQL slot holds, the load on the source | The runner's heap is a setting of the host (`cdc.runnerHeapMB` of the package's configuration file, default 512, section 13) and the queue between the connector and the socket is bounded in bytes (`cdc.inflightBytes`, default 32 MiB) so that a slow applier stops the connector; the spool is phase 24's (`spoolQuotaBytes`); a PostgreSQL slot is under phase 24's R8 caps and its WAL allowance; the **snapshot rate** (`cdc.snapshot.maxMBps`, chunk size and the pause between chunks) and `snapshot.max.threads` bound the load on the source, and the preflight prints what a snapshot does to the source (the locks it takes, the long transaction it holds) | unit: the arithmetic; cluster test: a stalled applier stops the runner at the bound and the runner's resident memory stays under the heap plus a fixed margin (M3) |
| C17 | **Every operation is audited and needs a role; `kingres-cli` has every operation** | Section 21 and 20; roles `kingres_admin`, `kingres_ops`, `kingres_readonly` | contract test: the audit actions of the closed enum; the CLI table test |
| C18 | **Nothing restarts a server, fails over or changes a running instance by itself** | The feature never restarts or reloads an instance. It creates and changes objects in the target database through the router (tables, roles, grants, triggers, the progress row) and a source's objects only as section 7 and 11 say; the one change of a running instance it can cause is the **reload** of `pg_hba.conf` for the applier role's rule, if the node rules do not already admit it (C6): started explicitly by the administrator with the rule shown, by the path of the network settings, never a restart; every other connection of the feature is outgoing | cluster test: a full mirror per kind with the restart counter of every instance unchanged |
| C19 | **A mirror target is durable: an acknowledged transaction survives a failover of its group** | The progress row (map group) says a transaction is applied, and the source was told so (a slot's confirmed position, the runner's acknowledgement); a database whose durability is `async` (`synchronous_commit = local`, `api/openapi.yaml:10916`) can lose acknowledged commits of **another group** at that group's failover, leaving a position that claims rows that are gone, which neither the fence nor the record position can see. **The preflight refuses a target database with durability `async` (`durability_async`), the start and every keeper pass check it again, and a change of the setting while a mirror exists is refused (`database.update`, the matrix row of section 22); `sync` and `syncApply` are accepted.** An acknowledgement that accepts `async` with the drift check forced on is **not offered** until the owner decides (question P25-12). Even with `sync`, a failover that promotes a standby that was not in the quorum is phase 5's own bound and is said in the guide | unit: the check on every durability value; cluster test: an `async` database is refused, `database.update` to `async` is refused under a mirror, and a failover of a group with `sync` in a stream of random changes loses nothing |

## 4. The common change-event format (CCE)

The CCE is the one interface between a **source adapter** (the native PostgreSQL reader in `kingresd`, or the runner of Debezium) and the **applier** (section 5). It is defined as a Go interface that both
producers implement and one consumer reads, and, for the runner, as a framed message stream on a local socket (section 8). Everything the applier needs for exactly-once, ordering, transactions, the shape
checks and the mapping of values is in it, and nothing of a connector's own types, so that a native MySQL connector can replace Debezium later without a change of the applier (D3).

### Objects

| Object | Fields | Notes |
|---|---|---|
| `Hello` (producer to applier, once per connection) | `cceVersion` (1), `producer` (`native-pg` or `runner`), `producerVersion`, `kind` (`postgres`, `mysql`, `mariadb`, `sqlserver`, `oracle`, `db2`), `sourceVersion` (the server's own version text and number), `sourceId` (the identity of the source server as the connector reads it: PostgreSQL system identifier, MySQL `server_uuid`, SQL Server `database_id` plus server name, Oracle DBID and container, Db2 database name), `capabilities` (the closed list: `txnMetadata`, `snapshotIncremental`, `snapshotInitial`, `truncate`, `beforeImage`) | The applier compares `sourceId` with the one stored at the start of the mirror: a different source (a restored copy, a promoted standby that is a different server) is `source_changed` and stops the mirror, unless the kind's rule for continuity says otherwise (MySQL and MariaDB with GTID continue across servers: section 4, "Position") |
| `Structure` (before the first event of a table, and again on any change) | `table` (`schema`, `name` as the source spells them), `structureId` (a number local to the connection), `columns[]`: `name`, `ordinal`, `sourceType` (the source's type name as the catalog gives it), `length`, `precision`, `scale`, `nullable`, `keyOrdinal` (0 if not part of the key), `generated`, `unsigned`, `charset`, `digest` (SHA-256 of the canonical list) | The key is the primary key; when a table has none the adapter reports no key and the applier applies rule T-key (section 6). The descriptor list, not the digest alone, is what C8 compares |
| `Txn` (one source transaction, in one or more frames) | `txnId` (the source's transaction id as text), `position` (below), `commitTime` (the **source's** clock, microseconds, UTC), `seq` (a number local to the connection, increasing by one per transaction), `events[]`, `fragment` (0, 1, ...), `final` (bool) | Only a **committed** transaction is sent; a rolled-back one is never delivered. A transaction of more than `cdc.frameMaxBytes` (default 8 MiB) is sent in fragments in order; the applier spools them (phase 24's spool) and applies at `final` (C4) |
| `Event` (inside a `Txn`) | `ord` (position in the transaction), `op` (`c` insert, `u` update, `d` delete, `r` snapshot read, `t` truncate), `structureId`, `before` and `after` (rows: an array parallel to `columns`, each value a string or null, or the marker `unavailable` for a value the source did not send), `snapshot` (for `r`: the table's snapshot id and `last` for the last row of the snapshot of that table) | `before` is present when the source gives it (`beforeImage` capability); the key is read from `after`, and from `before` when the key changed. `unavailable` is a value the source did not log (a PostgreSQL TOAST value that did not change, an Oracle LOB): the applier never writes it (rule E5). **Per kind**: PostgreSQL (an unchanged TOAST value), Oracle (a LOB; the table is a blocker unless the column is excluded, section 9); MySQL and MariaDB with `binlog_row_image = FULL` (required) and SQL Server's CDC (every captured column) send full images; Db2: **[Needs verification]** X6. A table of a kind that can send `unavailable` values and that is not a blocker has the marker handled by E5 only |
| `Heartbeat` | `position`, `commitTime` | Sent when the source is idle for `cdc.heartbeatSeconds` (default 60) **and only when the producer holds no open or unsent transaction and the heartbeat's order is not above the end of the last transaction it emitted** (a connector may have read events inside a transaction it has not completed, and some connectors end a transaction only when the next one starts; Oracle's offsets carry the oldest in-flight start as well as the commit; a position taken then would be past a transaction that a crash would lose). The native reader uses the position the decoder has **fully processed**, never the raw keepalive WAL end. The stored token is only ever the offset after a transaction's `END` or a heartbeat taken under that condition (trial R3 per connector, with a long-open transaction on Oracle and SQL Server). It is applied as an **empty transaction** that moves the committed position (a fenced update of the progress row only), so that an idle source does not leave the mirror's position in a log file that the source is about to purge (section 11) |
| `SchemaChange` | `table`, `kind` (`create`, `alter`, `drop`, `truncate`, `rename`, `other`), `text` (the DDL text, at most 8 KiB, never run), `position` | Informational, **except a `truncate`**: the producer wraps a DDL-derived truncate in **its own `Txn`** (the DDL's own position, GTID or id, so that `covered` and the fence apply to it: a truncate without a position could be replayed over rows inserted after it) with one `Event` of `op = t` (rule E4); every other kind is only shown: the **structure** of a data event is what C8 uses |
| `SnapshotMark` | `table`, `snapshotId`, `phase` (`started`, `chunkDone`, `completed`, `failed`), `rows`, `lastKey` | Reports the progress of an incremental snapshot or an initial one; the applier moves the table's state on `completed` (section 7) |
| `Observe` (applier to runner, in place of `Start`), `Retention`, `Head`, and `Structure` objects with no events (runner to applier) | `Observe`: what to read (retention, head position, live structure of the listed tables); the answers | A read-only session of the observer (section 8, section 18); it never streams and writes nothing; a streaming session answers the same requests over its own connection |
| `Alive` (runner to applier every 5 s) | `rssBytes`, `queuedBytes`, `connectorState`, `lagMillis` (as the connector reports it) | Not part of the stream; for the keeper and the metrics |
| `Ack` (applier to producer) | `upToSeq` | The last `seq` whose cluster transaction committed (with its progress row). The producer releases its window up to it (C16) and, for a producer that needs it, tells the source (PostgreSQL: the standby status update of the slot, never ahead of the committed row, phase 24 R9) |
| `Start`, `Pause`, `Stop`, `Snapshot` (applier to producer) | `Start`: the `position` token to resume from (empty for a first start), the kind-specific properties (the closed list of section 8), the tables with their key columns and the snapshot instructions; `Snapshot`: tables and `snapshotId` | A producer that is told to start at a token never starts anywhere else |

**Values.** Every value is one of: JSON `null`; a **string in the canonical text of its family**; or the marker `unavailable`. The families: `int` (optional minus sign and digits), `decimal` (digits with an optional point, never an exponent, never rounded; the runner writes it with `toPlainString`, since `BigDecimal.toString` can use an exponent for a negative scale, and the canary holds a negative-scale Oracle literal), `float` (the shortest text that
reads back to the same value, `NaN`, `Infinity`, `-Infinity`, `-0`), `bool` (`t` or `f`), `date` (`YYYY-MM-DD`, with `BC` for years before 1), `time`, `timestamp` (`YYYY-MM-DD HH:MM:SS[.f...]`, up to nine fractional digits), `timestamptz`
(the same with a `+00` offset: the instant in UTC; the source's original offset in a field of its own only where the kind has one), `interval` (ISO 8601 duration), `text` (UTF-8; a NUL is an error), `bytes` (lower-case hex), `json`, `uuid`, `other` (text, for what has no family).
The adapter **never rounds, truncates or converts a zone**; every decision that can change a value is made in one place, by the mapper of `kingresd` (section 10), with the descriptor in hand and the acknowledgement of the administrator.

**Position.** The position of a transaction is the one thing that makes exactly-once work, and a single number does not serve all kinds (consequence 5). A position is `{kind, order, ties, gtid, token}`:

| Kind | `order` (a byte string compared as bytes) | `ties` | `gtid` | `token` (the resume point, JSON, at most 16 KiB; the runner's offset after the transaction's `END` event **[Needs verification]** trial R3) | `covered(progress, txn)` | `advance` |
|---|---|---|---|---|---|---|
| PostgreSQL | commit end LSN, 8 bytes big-endian | none | none | the LSN text | `txn.order <= progress.order` | `order = txn.order` |
| MySQL with GTID | none (kept for display: binlog file number and position) | none | the **executed GTID set** (uuid:interval list), at most 64 KiB | the offset map (file, position, GTID set) | `txn.gtid` is a member of `progress.gtid` | add `txn.gtid` to the set |
| MySQL without GTID (acknowledgement `no_gtid`) | `(file number u32, position u64)` | none | none | file and position | `txn.order <= progress.order` and `sourceId` unchanged | `order = txn.order` |
| MariaDB | none | none | per **domain**: the highest sequence number (`domain-server-seq`) | the offset map | `txn.seq <= progress.gtid[txn.domain]` | `gtid[domain] = seq` |
| SQL Server | `commit_lsn`, 10 bytes | none | none | `commit_lsn` and `change_lsn` | `txn.order <= progress.order` | `order = txn.order` |
| Oracle | `commit_scn`, 8 bytes | the ids of the transactions already applied **at exactly that commit SCN** (two commits may share one) **[Needs verification]** trial X4 | none | the offset map (SCN, commit SCN, ...) | `txn.order < progress.order`, or equal and `txn.txnId` in `ties` | if greater: `order = txn.order, ties = {id}`; if equal: add the id |
| DB2 | the commit sequence of the capture tables, 10 bytes | as Oracle | none | the offset map | as Oracle | as Oracle |

For the ordered kinds `covered` is true for **every** order at or below the committed one, so it cannot tell a replay from a source that went backwards; that is what the two checks of C3 are for (strictly increasing inside a session, and the source's head never below the committed position at start and at every pass). **Storage of a large position**: a MySQL GTID set (up to 64 KiB) is monotone, so the progress row stores it as a **delta** since the last full copy and writes a full copy every `cdc.positionFullEvery` commits (default 1000), to keep the hot row small on the map group's primary; the size and churn are measured in SC1 with a realistic set of many intervals (M10). The **source continuity** rule: a mirror continues across a change of the connected server only for MySQL and MariaDB with GTID (a promoted replica
has the same GTIDs); for every other kind a different `sourceId` is `source_changed` and the mirror stops (a restored source has a different history).

**Source names to target names** are decided at the preflight (section 14, `cdc_mirror_table`): the target schema and name per table, `name_case` (`lower` by default: Oracle's `CUSTOMERS` becomes `customers`; `exact` quotes the name as is), a name longer than 63 bytes or two names that collide after the rule is a **blocker**
(`name_collision`), and every identifier in a statement of the applier goes through `quote_ident` (phase 24's R17).

## 5. The generalised applier

The applier of phase 24 (section 11 there) takes the CCE instead of `pgoutput`. What stays, unchanged and by the same code: the bounded queue and the spool, the group of source transactions joined into one cluster transaction (`applyGroupTx`, default 100 or 50 ms), the statements in pipeline mode,
the batched forms (`INSERT ... SELECT ... FROM unnest(typed arrays)`, `UPDATE ... FROM unnest(...)`, `DELETE ... USING unnest(...)`), the session settings (`session_replication_role = origin`, `synchronous_commit = on`, `lock_timeout`, a forced `search_path`, schema-qualified and typed names), the fence of R9 with its term, the restore epoch and the check against the
record, the throttle that gives way to a failover, rebalance, server operation and upgrade (C14), `KS001` repeats, three tries for a deterministic error. This is the part that "is not lost"; what is **added or changed** is below, each with the guarantee it must keep.

| # | Change | Guarantee kept, and how |
|---|---|---|
| E1 | **The input is the CCE** through the interface `cce.Source`; phase 24's `pgoutput` receiver becomes the **native PostgreSQL adapter** that produces CCE `Txn` objects, and the applier core no longer knows the wire format. The applier is written against the CCE from the start (F1) | R9 and R17 of phase 24 are properties of the core; the unit tests of phase 24 run on the CCE |
| E2 | **The position is a `Position` of the kind** (section 4), stored in a row of `kingres_mirror.progress` (section 14) with `commit_seq` (a counter that rises by one at every committed cluster transaction of the mirror), `term`, `position` (JSON), `order` (bytea), `restore_epoch` and `updated_at`. The fence reads the row `FOR UPDATE`, requires the expected `commit_seq` and a term not newer than its own, tests every transaction with the kind's `covered` function (skips and counts the covered ones) and ends with `UPDATE ... SET commit_seq = commit_seq + 1, position = $p, ... WHERE mirror_id = $1 AND commit_seq = $prev AND term = $mine`, zero rows aborting. Phase 24's own table (`kingres_transfer.progress`, one LSN) is the same code with kind `postgres` and stays what it is | exactly once (C3): a crash after the commit leaves the row at the new position, a crash before leaves it at the old one, the replay is skipped by `covered`; the in-doubt two-phase transaction of an earlier applier is waited for by `FOR UPDATE` |
| E3 | **Ops**: `c` is a strict `INSERT` (a duplicate key is an anomaly: `unexpected_duplicate`, the table is blocked) once the table is `mirrored`, and an **upsert** while the table is `snapshotting` (section 7); `u` is an `UPDATE` by key (a key change is a delete of the old key and an insert of the new) **whose rows affected must equal the number of distinct keys of the statement: zero or a short count is the anomaly `row_missing` for `u` as for `d`** (an ignored update continues a divergence unseen), except while the table is `snapshotting`, when `u` is an **upsert from the complete after image**; `d` is a `DELETE` by key (zero rows is an anomaly `row_missing` unless the table is `snapshotting`); `r` is always an **upsert**: the router may not support `INSERT ... ON CONFLICT` on a distributed table (trial X13), so the portable form is, in the same cluster transaction, `DELETE FROM t USING unnest(keys) ...` of the keys of the batch followed by the batched insert | no gap and no duplicate between a snapshot and the stream (C10); a strict apply elsewhere is what makes a divergence loud instead of silent |
| E4 | **`t` (truncate)** is applied as `TRUNCATE` through the router with the mirror's `truncate` option: `apply` (default, question P25-6) or `block` (the table is blocked with `truncate_seen`). Every applied truncate is an event of the mirror's journal and a counter. The preflight says per kind whether truncates are **reported** (the capability `truncate`) or **not reported**. **A mirror of a source whose connector does not report a truncate is refused unless the request carries `acknowledge: truncate_not_seen` or the drift check is on for that mirror** (the owner's decision, question P25-13; until it is answered the refusal stands), because such a truncate would leave the target diverged with no message | a faithful mirror, loud |
| E5 | **A value `unavailable` is never written.** An update with such a column is applied for the columns present only. When the row is **absent** from the target (a table that is being snapshotted, E3) the applier reads the full row from the source **by key** through the adapter's `readRow` (the native adapter on its read connection; for a Debezium kind the connector's tables with `unavailable` columns are a blocker at the preflight, section 9, so the case does not arise) | no silent loss of a column |
| E6 | **The shape checks are on the descriptor** (C8): a changed descriptor blocks the table; the whole stream does not stop, so the applier must run with a **set of blocked tables**: their events are skipped (counted), **with `onBlockedTable = skip` only** (the default `pause` stops the mirror before the transaction, C4): the transactions still apply for the other tables, and the position moves on, so a blocked table never holds the others back and its skipped events are the reason it must be re-snapshotted (section 6) | the one deliberate partial application of a source transaction, bounded and shown (C4) |
| E7 | **Type mapping** (section 10) turns the canonical text of a column into the text of the target's type in one place, before the statement is built; the statements pass the values as typed text arrays, so the server parses them with the target's own input functions | C7; a value that does not parse stops the mirror with the table and column |
| E8 | **The write role** is the mirror's applier role (`kingres_mirror_apply_<id>`), by `SET ROLE` of the service role's session (phase 24's V4: the router opens the node connections as the current user, F10). It holds the write privileges on the mirrored tables and `SELECT, UPDATE` on its progress row, and nothing else; the structure (tables, owner, grants, trigger) is made by the service role after the shape grammar of phase 24 for a PostgreSQL source and by a **closed generator** for the others (the statement text is built from the mapped types and quoted names only, never from a source's text) | the bound is not weakened (T-j): if V4 fails, nothing of this phase that writes waits for another way, as phase 24's incoming direction does |
| E9 | **Cross-group transactions** are the router's two-phase commit as in phase 24 (ADR 0009): the progress row is a local table on the map group's primary, the changes may be on several groups, and the cluster transaction commits them together or not at all; a mirror of tables of a distributed schema of one group is a single-group transaction | R9 of phase 24 |
| E10 | **Heartbeats** are applied as empty transactions (a fenced update of the progress row only, at most one per `cdc.heartbeatSeconds`), so the position keeps up with an idle source; **a producer sends one only when it holds no open or unsent transaction** (section 4) | retention (section 11) |
| E11 | **The throughput gate**: the generalised applier fed from a recorded CCE stream must reach phase 24's S1 numbers, with the mapper in the path; the CCE's decode cost is measured with it (section 26, SC1) | S1 |
| E12 | **A merged statement never holds the same key twice** (the same rule as phase 24's section 11): a run of updates, deletes or inserts is **split at the first key that already occurs in it**, because `UPDATE ... FROM unnest(...)` applies one of several matching rows and PostgreSQL does not say which; the statements keep the order of the source, a hot row costs one statement per change, and the rows affected must equal the number of distinct keys (E3) | exactly once and unchanged (C3, C5); test: the same key in 2, 3 and 100 consecutive transactions of one group, per op |

**Sessions and load.** One applier per mirror (a goroutine of the leader) and up to `cdc.maxMirrors` (default 4, bounded by the connection budget of the leader's instance and by the runner's memory) at once; the applier's sessions count against the group's connection limit like any
client and are named `application_name = 'kingres-cdc'`.

## 6. The permanent mirror

### States

| State of the mirror | Meaning |
|---|---|
| `draft`, `preflight`, `ready` | Defined, being checked, checked and not started (as phase 24's) |
| `preparing` | The target structure, roles, guard and progress row are being made (task `cdc.prepare`) |
| `snapshotting` | At least one table is being copied (an initial snapshot runs before the stream starts; the stream runs beside the copy only for an incremental snapshot) |
| `streaming` | Every table is `mirrored` or `blocked` or `excluded`; the stream is current |
| `degraded` | `streaming` with at least one table `blocked` or `failed` **and `onBlockedTable = skip`** (an alert says which); with the default `pause` a blocked table pauses the mirror instead |
| `paused` | An administrator or the setting `cdc.paused` stopped the applier at a transaction boundary (the runner is disconnected after `cdc.pauseDisconnectMinutes`, default 10) |
| `stopping`, `stopped` | An administrator ended it; what happens to the tables is chosen at the stop (below) |
| `broken` | The mirror cannot continue and nothing was changed by that: `position_lost`, `source_regressed`, `order_regressed`, `txn_incomplete`, `durability_async`, `restore_epoch_changed`, `progress_behind_record`, `source_changed`, a guard that was found broken; resolved only by an administrator |
| `failed` | The preflight or the prepare failed; nothing is running |

A mirror has no end state of its own: it runs until an administrator stops it. **A table** has its own state: `pending`, `snapshotting`, `mirrored`, `blocked` (C8, or a truncate with `truncate = block`, or an anomaly), `failed`, `excluded`, `released`.

### The guard, in statements

For each mirrored table, made by the task `cdc.prepare` as the service role through `extguard` and with schema-qualified, typed statements (the target database may belong to a user whose objects are not trusted), in this order, each step idempotent and recorded in `cdc_mirror_object` before it is made:

1. `CREATE ROLE kingres_mirror_<id> NOLOGIN` (the owner) and `CREATE ROLE kingres_mirror_apply_<id> LOGIN` with no password (the writer; section 3, C6, says why it must be able to log in and how it is admitted); `GRANT kingres_mirror_apply_<id> TO <service role>` (so that `SET ROLE` works, V4); no other membership, ever;
2. the schema `kingres_mirror` (progress, the guard function), owned by the service role; the table's schema is the administrator's choice and the requesting role needs `CREATE` on it;
3. the table, created by the generator and **owned by `kingres_mirror_<id>`**, with its primary key (**the generator never adopts, alters or drops a table that already exists**: a source table whose target name is taken by any object is `name_collision`); distributed, reference or local by the distribution call while it is empty (phase 24's order);
4. `REVOKE ALL ON t FROM PUBLIC`; `REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON t FROM kingres_mirror_<id>`; `GRANT SELECT ON t` to the roles the administrator names (default: the requesting role); `GRANT INSERT, UPDATE, DELETE, TRUNCATE, SELECT ON t TO kingres_mirror_apply_<id>`;
5. `CREATE TRIGGER kingres_mirror_guard BEFORE INSERT OR UPDATE OR DELETE ON t FOR EACH ROW EXECUTE FUNCTION kingres_mirror.guard('<applier role>')` and the same `BEFORE TRUNCATE ... FOR EACH STATEMENT`; the function is a PL/pgSQL function of the service role that raises `42501` unless `current_user::text` equals its argument, with `search_path` fixed by `SET` on the function; the trigger is of kind `O` (P1, consequence 2). **[Needs verification]** trial X11: that a `BEFORE ROW` trigger on a hash-partitioned **distributed parent** is executed on the node that stores the row when the router forwards the write, that a bucket move, a split and a rebalance keep it on the partitions that are attached, and that `create_distributed_table` and the online table operations carry or do not carry the owner, the grants and the trigger (the integration of K10: the swap makes a new table). If an online operation drops the guard, the exclusion row `KX-P25-B` refuses table operations on a mirrored table (section 22) and the keeper's audit sees the rest;
6. the row of the mirror in `kingres_mirror.progress` and its initial position.

**What this binds and what it does not (said plainly, to be in the console and the guide).** Bound by PostgreSQL's own privileges: every role that is not a superuser, **including the owner of the schema and the administrators of the database**, for `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, `COPY FROM`,
`MERGE` and `INSERT ... ON CONFLICT` (all need the privileges revoked in step 4); **a member of `pg_write_all_data` is not bound by privileges**: that role is allowed INSERT, UPDATE and DELETE on every table whatever its ACL says (`src/backend/catalog/aclchk.c:3389-3392`), so only the guard trigger stops such a member, and a member who also holds the grant of `SET` on `session_replication_role` switches the trigger off for a write that stays on one group; the audit lists both memberships and raises `mirrorGuardBroken`, and the preflight can refuse them (`cdc.requireNoOtherSuperusers` also covers them). A **superuser is not checked for privileges**, but the trigger fires for it in the `origin` role (P1) and refuses it, so an **accidental** write by a superuser is stopped too. **What a deliberate superuser can still do:** `SET ROLE` to the applier role; set
`session_replication_role = replica` for a write that touches one group (the router refuses a cross-node write in that role, F9, but a write to a local table or one group goes through); `ALTER TABLE ... DISABLE TRIGGER` or drop the trigger; change the grants. No setting of PostgreSQL stops that without a patch of the core (D4). The design does what can be done outside the core: the audit of the keeper
(C6) **detects the catalog changes** (trigger, owner, grants, membership) at the next pass and raises `mirrorGuardBroken`, the guard function is in a schema that only the service role may change, `pgaudit` (on the phase 15 list) can log the statements, and the preflight can refuse a mirror while the database has login superusers
other than the service role (the setting `cdc.requireNoOtherSuperusers`, default off; question P25-5). A write that a superuser made with `SET ROLE` to the applier role is **not** seen by the audit; it is found only by the drift check, if it is on.

**The drift check** (setting `cdc.drift.mode`: `off` or `sample`, default `off`, because it reads the source). When on, per table at `cdc.drift.intervalMinutes` (default 1440) it reads a random key range of `cdc.drift.rangeRows` rows (default 10,000) from the target, then from the source, and compares the digests of the canonical rows, **only when the range is quiet**: it first reads the source's current position and waits until the mirror's committed position covers it, reads the range on both sides, reads the source's position again and
accepts the comparison only if no transaction of the stream touched the range in between (it checks the range's keys against the events applied meanwhile, which the applier counts per table by key range); an inconclusive range is skipped, three skips are logged. A difference raises `mirrorDiverged` (critical) with the table and the range. It is **a net, not a guarantee**: it samples, and it needs read access to the source's tables (the same user as the snapshot). **[Needs verification]** trial X14 for the false-positive rate under write load.

### Pause, stop, re-snapshot, release

- **Pause** (`pauseCdcMirror` or `cdc.paused`): the applier finishes the cluster transaction it has and stops; the runner stops reading (its window fills and the connector blocks) and is disconnected after `cdc.pauseDisconnectMinutes`; a PostgreSQL slot stays and holds WAL under phase 24's caps (R8); **for the other kinds the source's log goes on being purged** (section 11), the observer (a short-lived second runner session, section 18) goes on reading the headroom and the live structure of the source while the streaming runner is disconnected, the console shows the headroom (or "unknown since T" when no reading exists), and `cdcRetentionRisk` is raised at 50 percent.
- **Resume** (`resumeCdcMirror`): the keeper starts the runner from the committed position (C3); if the position is gone the mirror is `broken` with `position_lost` (C11).
- **Stop** (`stopCdcMirror`, `kingres_admin`, with a confirmation text): the applier and the runner are stopped, the PostgreSQL slot and publication are dropped (the standard removal of phase 24's R2), and the administrator chooses `tables: keep` (the tables become ordinary tables: the trigger, the extra grants and the roles are removed, the owner is set to the requesting role, the progress row is dropped, the marker comment is removed; **the mirror cannot be resumed afterwards without a new snapshot**, because the tables may now change) or `tables: drop` (confirmed again). A stopped mirror's record stays for `cdc.retentionDays` (default 30).
- **Re-snapshot** (`resnapshotCdcMirror`, all tables or a list; `kingres_admin`): for a table, the applier **blocks** it if it is not already, the table is **truncated and reloaded** (the first version; the console says that the table is empty and then partial for readers until it is `mirrored` again, and the request names `acknowledge: table_unavailable:<table>`), a new snapshot of it is run by section 7, and the table's descriptor list is replaced by the new one (so a changed structure is adopted by dropping and creating the target table from the generator, after the administrator's confirmation of the new column list). **A refresh in place** that keeps the table readable (an upsert of every chunk and a sweep of the keys the source no longer has) needs the key list of each chunk, which Debezium's chunks do not give, so it is a later increment with its own chunk reader (question P25-8). A whole-mirror re-snapshot (after `position_lost`) is the same for every table, in `cdc.snapshot.workers` at a time.
- **Retry of a table** (`retryCdcTable`): allowed only for a table that is `failed` (never applied) or `blocked` with `skipped_events = 0` (a blocked table that skipped nothing, for example one stopped by `pause` before a transaction); **a table that skipped events is never resumed without a re-snapshot**, because it missed changes: the operation answers 409 `resnapshot_required`. A table that went `mirrored` never goes back to strict mode except after its snapshot completed and the committed position has passed the snapshot's mark (section 7, `mirrored_at`).
- **Release** (`releaseCdcMirrorTables` on a database whose tables carry a mirror's guard but no mirror record): removes the guard of an **orphan** (the restored copy of a database, a clone, the database of a mirror that was deleted by an abandon), so the tables become ordinary tables again. A guard whose mirror is gone is never removed by itself.
- **Cutover** (a mirror becoming a migration: the level wait, the verification, the sequences and the foreign keys of phase 24's section 11, then a stop with `tables: keep`) is **not in the first release** (question P25-7). The design leaves it room: the level test per kind is "the source's current position is covered by the committed position" (readable for every kind: PostgreSQL `pg_current_wal_flush_lsn()`, MySQL `@@gtid_executed`, SQL Server `sys.fn_cdc_get_max_lsn()`, Oracle `v$database.current_scn`, Db2 the capture's own position; **[Needs verification]** by the per-kind trial), and the rest is phase 24's task.

### Tables without a key (T-key)

As in phase 24 (section 13 there): **refused** with `tables_without_key`, or the table is **excluded**, or it is declared **append-only** by `acknowledge: insert_only:<table>`: it is copied and its inserts are carried; an `UPDATE` or `DELETE` of it on the source blocks the table with `change_not_carried`. A table without a key above 2 GiB is refused.
A table whose only key is a **unique index over nullable columns** is without a key. A source's primary key that is **changed** at the source (a different key column set) is a structure change (C8).

## 7. Snapshots: the initial copy without gaps or duplicates

**Two ways, chosen per table.** The owner asked for both (requirement 2): an **initial snapshot** at the start and the **incremental snapshot** of the DBLog method for large tables. A table is copied by the first when its size is below `cdc.snapshot.incrementalMinBytes` (default 10 GiB) and by the second above it, or when the administrator
chooses (`snapshot: initial | incremental | auto`, default `auto`); a re-snapshot of one table while the others stream is always the second.

### The initial snapshot (one consistent point, then the stream)

The connector reads every table of the initial set at one consistent point `P` of the source and then streams from `P` (Debezium's `snapshot.mode=initial`, G4; PostgreSQL native: phase 24's copy at `copy_lsn` per table, which this design keeps for PostgreSQL's initial set). **No change is lost and none is applied twice**, because the stream starts exactly at `P` and the rows are the state at `P`. Rows arrive as `r` events in snapshot transactions that carry no position of their own and
do not advance the committed position (the position moves when the stream starts); they are applied as upserts. **It is not resumable**: a crash during it empties the tables that were `snapshotting` and starts them again (a limit of the first version, as phase 24's). **What it costs the source** is printed by the preflight per kind (section 9: the locks and the long transaction), and **the source's log must outlive it**: the stream starts at `P`, so the log from `P` must still exist when the snapshot ends. The preflight refuses an initial snapshot whose estimated time (size over `cdc.snapshot.maxMBps` and the measured read speed of the preflight) is more than half of the source's retention (`snapshot_too_long`, with the incremental way offered).

### The incremental snapshot (chunks between watermarks, the stream goes on)

The method is DBLog's, as Debezium implements it (G5): the stream runs from the start; for each table a chunk of `cdc.snapshot.chunkRows` rows (default 10,000) ordered by key after the last one is read; a **low watermark** is put in the log before the read and a **high watermark** after it; the changes of the stream between the two for keys of the chunk **replace** those rows of the chunk (the chunk's row for such a key is dropped, because the stream's event is at least as new); the rest of the chunk is emitted at the high watermark as `r` events.
The three cases that make it correct, for a row `k` of the chunk: a change of `k` committed **before the low watermark** is in the chunk's read and was applied before it; a change **inside the window** is delivered by the stream, and the chunk's row for `k` was dropped; a change **after the high watermark** is a later event. So the table converges to the source's state, and the applier needs only that every row event of a table that is `snapshotting` is an **upsert** (E3), because a row may arrive first as an update of a row that is not yet in the target.
A chunk is applied in one cluster transaction with its `chunkId`; chunk transactions **bypass `covered`** (they are not source transactions) and are idempotent, so a replay of one after a crash is harmless; the last key of each table is stored in the progress row (`snapshot_cursors`), so a crash resumes the table after its last committed chunk (the runner passes it as an additional condition of the snapshot signal, **[Needs verification]** trial X5; without it the table restarts). **One resume state only**: Debezium's own offset also holds its incremental-snapshot state, which on a restart would make the connector resume a snapshot by itself for a table that the applier has since excluded or blocked; the runner therefore **removes the incremental-snapshot keys from the token it seeds** and the only cursor is the one in the progress row (`snapshot_cursors`), passed with each `Snapshot` frame; trial X5 includes a crash between the commit of a chunk and the commit of the token.
Events of the stream that arrive for a table in `snapshotting` while its row is absent are applied as upserts from their complete after-image (E3). **Replay and the window:** after a restart the stream is replayed from the committed position while a chunk may be read from the source's present state, which is newer than the replayed stream; this applies a newer row and then replays older events over it, and the final state is right, because every event of a `snapshotting` table is a set of the whole row and the stream ends at the present. **The change from `snapshotting` to `mirrored` is atomic with the position**: the keeper sets `mirrored` only after it has read back that the progress row's position has passed the snapshot's `completed` mark, and stores that position in `cdc_mirror_table.mirrored_at`; **strict mode applies only to transactions above `mirrored_at`**, so a replay of window events after a crash between the mark and the state change is still applied as upserts.

### The watermark channel and the signals: what writes to the source

| Kind | Trigger of a snapshot (kingresd to the connector) | Watermarks | Writes to the source |
|---|---|---|---|
| PostgreSQL (native) | the applier itself | `pg_logical_emit_message(false, 'kingres-cdc', <json>, true)` before and after each chunk, decoded by `pgoutput` with the option `messages` (P2) and recognised by prefix; the chunk is read by an ordinary query of the reader's own connection **after** the low message was written and the high message is written **after** the read | **WAL only**: one small message per chunk end; no table, no object; **still a write to the source's log, so it needs `acknowledge: source_log_message` (the owner's decision, question P25-10; until then without it a large PostgreSQL table is copied by the initial per-table copy of phase 24 under the retention bound)**. Needs `EXECUTE` on the function (trial X8) and PostgreSQL 14 or later (the supported 15 to 19 have it) |
| MySQL, MariaDB | a signal of the runner's own **in-process channel** (`SignalChannelReader`, G5), fed by the `Snapshot` frame | read-only incremental snapshot with the executed GTID set as the watermark (G5, needs `gtid_mode = ON` for MySQL **[Needs verification]** X1) | **nothing**, when the read-only mode works; MariaDB: **[Needs verification]** X1 whether the pinned line has it; if not, as the next row |
| SQL Server, Oracle, Db2 | the in-process channel | the signal table in the source (`signal.data.collection`): the connector inserts the two watermark rows; the table must exist, be writable by the connector's user and (SQL Server, Db2) be captured **[G]**. Where the pinned line has a read-only mode for the kind, it is used and nothing is written (**[Needs verification]** X2, X4, X6) | **rows of one table that the source's administrator creates**. Offered only with `acknowledge: signal_table_writes:<schema.table>`; **the product never creates the table or a grant**; the preflight prints the statements the administrator runs |

If a kind has neither a read-only mode nor an acknowledged signal table, its large tables are copied by the **initial snapshot only**, under the retention bound above; a table that does not fit is refused with the two ways to proceed named.
**The trigger is never the `source` channel** (a signal written as a row by the administrator) and never Kafka or a file: the runner's in-process channel is fed from the socket, so no signal row is read from the source and no file is read from disk (C9).

### What the snapshot does to the source, printed at the preflight

Per kind (**[G]**, section 9): MySQL takes a global read lock for the moment of reading the position and the schema unless the configured locking mode avoids it, and holds a long consistent-read transaction; SQL Server takes table schema locks for the moment of the schema read and uses snapshot isolation if the database allows it; Oracle uses a flashback query as of an SCN (needs the undo to cover the duration);
Db2 takes table locks per its isolation setting; PostgreSQL holds a snapshot for the chunk query only (incremental) or for the table copy (initial), which holds back the source's vacuum for its duration. Each is a line of the report and an acknowledgement item where it can block writers of the source (`snapshot_locks:<kind>`).

## 8. The Debezium runner

### Debezium Engine in a small runner, not Debezium Server

| | Debezium Engine embedded in `kingres-cdc-runner` (chosen) | Debezium Server |
|---|---|---|
| What it is | A library in our own Java program (G1) | A Quarkus application with sink, source and configuration files |
| Delivery to `kingresd` | Our own protocol, in **batches with back-pressure and acknowledgement** | Fixed sinks: the HTTP sink sends one event per request; a custom sink is a Quarkus extension |
| Control of offsets, history, signals | Ours: custom offset store, schema history, signal and notification channels | Files and environment of the Server |
| Size and surface | A small fat set of jars, one JVM per mirror | Quarkus runtime, a REST/health endpoint, more jars |
| Configuration | A closed property list built by `kingresd` (C9) | Free-form `application.properties` |
| Risk | We own the runner's code (about 2,000 lines of Java, **[estimate]**) | We own a Quarkus extension and its upgrades |

**Decision: Engine.** Server's main advantage (a ready HTTP/Kafka plumbing) is of no use to a design whose transport is a socket to `kingresd`, and its configuration surface is the thing C9 closes. The owner's estimate of 3 to 4 weeks for the runner is for this.

**Version line and Java.** The runner pins **one Debezium release** of the newest stable line available at build step 0 (a milestone, candidate or snapshot build is never pinned), with its Kafka Connect API; the Java baseline of the 3.x line is 17 (G2) and the runner is built and run on **Java 21 LTS** (the JRE of every supported platform has it, section 13). **[Needs verification]** trial R2 settles the line (the connectors this phase needs, their tested source versions, their Java baseline) and whether a newer LTS of Java can be used. The pin is in a **lock file** (every jar with its SHA-256, generated and checked by the build, section 13); an update of Debezium is a change of the lock reviewed like any, shipped with a KingresDB release, never fetched at run time.

### What the runner does, and nothing else

1. Waits for one `Hello` and one `Start` frame on the socket (a missing `Start` within 10 s ends it).
2. Builds the connector's properties from the closed list (below), puts the credentials in memory only, builds the classpath from the connector's directory and the drivers' directory of its kind (section 12), checks the drivers' digests against the ones `kingresd` sent, and starts a `DebeziumEngine` with a **custom offset backing store** that is in memory and seeded with the token of `Start`; the engine's own offset flush is ignored (C9).
3. Runs the **canary** (C7) before the first event and reports `conversion_selftest_failed` or goes on.
4. Receives events in `handleBatch`, converts each `SourceRecord`'s `Struct` into CCE (type families of section 4, from the connector's own logical types; no rounding), assembles the descriptor (`Structure`) of the table from the record's schema **and the source's column metadata** (the JDBC `DatabaseMetaData`, because the record's schema alone loses the source type's name and length), splits transactions into frames at `END` and at `frameMaxBytes`, and puts them into a **bounded window** (`cdc.inflightBytes`); `handleBatch` marks the records processed when they are in the window and **blocks when the window is full**, which is the back-pressure; an `Ack` releases the window. (The engine's `markProcessed` therefore means "queued for `kingresd`", not "applied": the source of truth is the acknowledgement of the applier, C3.)
5. Sends `Alive` every 5 s; exits on end of file of the socket, on 60 s without a frame from `kingresd`, on an error it cannot recover from, and after `Stop`.

### The properties (the closed list)

`kingresd` builds the property map; the runner **rejects any property that is not in this list for its kind** (and checks every value's shape). All names are **[G]** and **[Needs verification]** against the pinned line (trial R1 lists the diff); the semantic is what matters.

| Group | Properties (semantic) |
|---|---|
| Fixed | `name`, `connector.class` (by kind), `topic.prefix` (the mirror id), `tombstones.on.delete = false`, `provide.transaction.metadata = true`, `include.schema.changes = true`, `event.processing.failure.handling.mode = fail`, `errors.max.retries = 0` (a failure stops the engine; the keeper restarts it with a backoff), `heartbeat.interval.ms` (no action query: **never** `heartbeat.action.query`, which writes to the source) |
| Connection | host, port, user, password, database (or service, SID, PDB), SSL mode and certificates (the `verify-full` equivalents only: the connection record has no weaker mode, as phase 24's), `connectionTimeZone` UTC, a unique **replica id** for the binlog reader (MySQL, MariaDB: `database.server.id`, allocated by `kingresd` from a reserved range per mirror, **checked for a collision at the preflight** against `SHOW REPLICAS` where visible: two readers with one id disconnect each other) |
| What to read | `table.include.list` (exactly the selected tables, escaped), `column.exclude.list` (only columns the administrator acknowledged as left out, section 10), no regular expressions of the administrator |
| Value handling | `decimal.handling.mode = string`, `time.precision.mode` as the kind needs so that no precision is lost (the finest the kind offers), `binary.handling.mode = hex`, `bigint.unsigned.handling.mode` as the kind needs, `interval.handling.mode = string`, `include.unknown.datatypes = false` (an unknown type is refused, not carried as bytes) |
| Snapshot | `snapshot.mode` of the request (`initial`, `no_data`/`schema_only`, `recovery`), never `when_needed`; `snapshot.locking.mode` and `snapshot.isolation.mode` (the least locking that is still consistent, per kind), `snapshot.max.threads`, `incremental.snapshot.chunk.size`, `signal.enabled.channels = kingres` and `notification.enabled.channels = kingres` (the runner's own in-process classes), `signal.data.collection` only with the acknowledgement of section 7 |
| Batching | `max.batch.size`, `max.queue.size`, `poll.interval.ms` (fixed by the runner within `cdc.inflightBytes` and `cdc.frameMaxBytes`; no setting of the administrator) |
| Storage | `offset.storage` (the runner's own class), `schema.history.internal` = the file history in the runner's state directory (below) |
| Kind-specific | Oracle: the LogMiner adapter, `database.pdb.name`, the mining strategy, the buffer type (memory), `lob.enabled` as section 9 says; SQL Server: `database.names` (one database per connector), encryption on and `trustServerCertificate` off; Db2: the database name |

### Offsets and the schema history

- **Offsets.** The runner is started from the token that `kingresd` holds (the offset map after the last committed transaction's `END`); the runner's store is memory; **nothing the runner persists is read for a position**. A connector that cannot start from the token (G3: the position is not in the source's log any more) fails with a code that the runner maps to `position_lost` (C11). The choice of the token as "the offset after the `END` event" and not "the offset of the last event" is what makes a restart begin at a **transaction boundary**; **[Needs verification]** trial R3 per connector that resuming from that offset delivers the next transaction whole and does not redeliver the committed one beyond what `covered` skips.
- **Schema history.** The connectors that need it (MySQL, MariaDB, SQL Server, Oracle, Db2; PostgreSQL native does not) keep a history of the source's DDL in a **file in the runner's state directory**; it is a **cache**. If it is lost or damaged the runner restarts the connector in the recovery mode of the kind (`recovery`, formerly `schema_only_recovery`, G4), which rebuilds the history from the source's **current** schema; that is correct only if nothing the mirror depends on changed between the committed position and now, so `kingresd` compares the descriptor lists that the rebuilt history gives with the stored ones before it applies anything (C8): a table that differs is **blocked** (and needs a re-snapshot), the others go on. A history file that is **ahead** of the committed position (the connector wrote DDL after it) is harmless: the connector restores up to the position it is given **[Needs verification]** R3. The history is per mirror, deleted when the mirror stops, and never carries a secret.
- **DDL events.** Per kind the connector emits the DDL text (MySQL, MariaDB, Oracle) or only a changed schema in the next record (SQL Server, Db2, PostgreSQL native); C8 does not depend on which (the descriptor of every data event is compared), the text only helps the human.

### The transport from the runner to `kingresd`

A **Unix domain socket** on the same host, and nothing else: the runner never listens on TCP and never connects to `kingresd`'s HTTP port or to any PostgreSQL instance. Reasons: no certificate, no key and no password of the cluster has to be in a process with a JVM and drivers; the access control is the file system and the kernel (below); there is no port to firewall; and the leader and the runner are on the same machine by construction (the keeper starts the runner on the leader's own server). The internal mutual-TLS API (`internal/internalapi`) is **not** used for this stream; it stays the channel between servers for the secrets and the reports (section 17).

- **Framing**: a 4-byte big-endian length and the payload, in the manner of the helper's protocol (F3) but with the bound of this protocol, `cdc.frameMaxBytes` (default 8 MiB, at most 64 MiB), and a first frame `Hello` with both sides' protocol versions; a frame over the bound or a version that is not equal closes the connection. The payload is JSON in the first version (the throughput gate decides whether a binary form is needed, section 26).
- **Authentication**: the socket is `root:kingres` mode 0660 (F3), so only the group `kingres` connects; the runner reads the peer's credentials of the connection where the JVM gives them (`SO_PEERCRED` through the JDK's extended socket options **[Needs verification]** J2) and refuses a peer whose user is not the service user; `Start` is the only way to give it work, and it carries nothing the runner could use before the credentials arrive. A process of the group `kingres` is already the service's own user, and an attacker who is that user can already read everything the service holds; the runner adds no weaker door.
- **Back-pressure and acknowledgement**: the window, the `Ack` and the bound of C16; a slow applier blocks the connector, a dead applier ends the runner (60 s).
- **Restart policy**: the keeper starts the runner by connecting to the socket; if it exits, the keeper restarts it from the committed position after `1, 2, 4, ... 300` seconds; after `cdc.runnerMaxRestarts` (default 10) in an hour the mirror is `paused` with `runner_failing` and an alert. A restart is **never** a new snapshot.
- **Observer sessions.** The reads that must go on while no stream runs (the retention headroom, the source's head position for the check of C3, the live structure of C8) are made by a **short-lived second runner session** (the same unit template, the same sandbox, the credentials sent in its `Start` frame, a read-only `Observe` request instead of a stream, a few seconds of JVM) that the keeper starts every `cdc.retentionPassSeconds` for a mirror whose streaming session is not connected (paused, or between restarts), and that a streaming session answers over its own connection with `Retention`, `Head` and `Structure` frames while it runs. For PostgreSQL the native reader's own connection does it. `kingresd` has no client of the other databases (the Go dependency policy accepts none of them, F8, and Oracle's and Db2's need the user's driver), and the observer holds no more than the streaming runner does.
- **Standard output.** The frames use the connection's descriptor, and the runner **redirects `System.out` to standard error before it loads Debezium or any driver**, so that no library writing to the console can corrupt the stream (the unit sets `StandardInput=socket` and `StandardOutput=socket`; the runner keeps the original output stream for frames, trial J1).
- **Adding a table to a running mirror** is not in the first release (a changed include list needs a connector restart and, for MySQL and SQL Server, the history handled); the administrator creates a second mirror or stops and starts the mirror.

## 9. The connectors: prerequisites, privileges, versions, limits, preflight

**Every statement in this section about a source database or a connector is [G] and [Needs verification] by the per-kind trial** (X1 MySQL, X3 MariaDB, X2 SQL Server, X4 Oracle, X6 DB2; the trial runs the connector of the pinned line against the versions of the table, on the developer's machine, in containers where the vendor allows them, and records the result in this section). What the preflight does for every kind, read-only, with `default_transaction_read_only`-like settings where the kind has them,
a statement timeout, and a fixed `application_name` where the kind has one: it connects through the egress rule and the verified TLS of the connection record, reads the version, reads the settings below, checks the user's privileges by reading the catalog (never by trying a write), lists the selected tables with their keys, columns, types and sizes, reads the retention (section 11), prints what a snapshot would do (section 7) and **what the product would write to the source (nothing, unless an acknowledged item says so)**, checks the name mapping, the type mapping (section 10) and the canary, and reads the state of the package, the JRE and the drivers on **every server** (section 13; a server without the runner is a blocker, because the leader may move to it).
Cloud-managed services of each database (Amazon RDS and Aurora, Azure SQL, Google Cloud SQL, Oracle on RDS) differ in privileges and in how retention is set; the preflight reports what it can read, and the first release supports **self-managed servers** (question P25-9).

### MySQL (8.0 and 8.4) and MariaDB (10.6 to 11.8)

| Item | Required **[G]** | Preflight check | If not |
|---|---|---|---|
| Binary log | `log_bin = ON`, `binlog_format = ROW`, `binlog_row_image = FULL` (MariaDB: the same) | `SHOW VARIABLES` | blocker `source_not_ready` with the statements the administrator runs; the product changes nothing on the source |
| GTID | MySQL `gtid_mode = ON` and `enforce_gtid_consistency = ON`; MariaDB has GTIDs always | `SHOW VARIABLES`, `@@gtid_executed` | MySQL without GTID: acknowledgement `no_gtid` (file and position; a failover of the source then ends the mirror, section 4); else as above |
| Identity | a `server_id` set; a replica id for the reader that no other replica uses | `SHOW VARIABLES`, `SHOW REPLICAS` where the user may | blocker `server_id_collision` (the runner's id is chosen by the product and checked) |
| User | `SELECT` on the tables, `RELOAD`, `SHOW DATABASES`, `REPLICATION SLAVE`, `REPLICATION CLIENT` (MySQL 8.4: the replica names of the same privileges; MariaDB: `BINLOG MONITOR`, `REPLICATION SLAVE`), `LOCK TABLES` only for the locking mode that uses it | `SHOW GRANTS FOR CURRENT_USER` | blocker `privilege_missing` naming the privilege |
| Retention | `binlog_expire_logs_seconds` (MySQL 8.0 default 30 days; MariaDB `expire_logs_days` or the seconds variable, default 0 = never) | the variable and the oldest file's time from `SHOW BINARY LOGS` | the headroom of section 11; below `cdc.retentionMinSeconds` (default 86400): acknowledge `short_retention` |
| Character set and time zone | any; the connection is read as UTF-8, the session time zone UTC | `character_set_server`, `@@global.time_zone`, `sql_mode` (zero dates, section 10) | notes and the acknowledgements of section 10 |
| What cannot be carried | tables without a key (append only or refused), MyISAM tables are carried but are not transactional on the source, `binlog_row_image` other than FULL, spatial types, virtual generated columns **[Needs verification]**, a binary log that is **transaction-compressed** (MySQL 8.0.20 and later `binlog_transaction_compression`) unless the pinned reader supports it (X1), tables with a generated invisible primary key (a key the user cannot see) | the catalog | refused or acknowledged per item |
| Source failover | with GTID the mirror continues on a promoted replica that has the transactions; a replica that lacks transactions the mirror already applied is `position_lost` | `@@gtid_executed` on reconnect | loud stop |
| The snapshot | a global read lock for a moment (or the least locking mode), a long consistent-read transaction; read-only incremental snapshot with GTID **[Needs verification]** X1 | printed | `snapshot_locks:mysql` acknowledgement |
| Writes to the source | **none**, with the read-only incremental snapshot; otherwise the signal table | printed | `signal_table_writes:<table>` |

### SQL Server (2017 to 2025; Standard, Enterprise and Developer editions; not Express)

| Item | Required **[G]** | Preflight check | If not |
|---|---|---|---|
| Edition and Agent | SQL Server Agent running (the capture and cleanup jobs are Agent jobs); Express has no Agent | `SERVERPROPERTY('EngineEdition')` and `Edition`; the Agent's state in `sys.dm_server_services` (where visible) and the existence and enabled state of the jobs `cdc.<db>_capture` and `cdc.<db>_cleanup` in `msdb` | blocker `edition_unsupported` (Express) or `agent_not_running` |
| CDC enabled | `sys.sp_cdc_enable_db` on the database and `sys.sp_cdc_enable_table` on every selected table; **the product never runs them** (they create objects and jobs in the source): the preflight prints the statements | `sys.databases.is_cdc_enabled`, `sys.tables.is_tracked_by_cdc`, `cdc.change_tables` (capture instance, captured columns, role) | blocker `cdc_not_enabled` per table with the statement |
| Captured columns | the capture instance holds the columns that existed when it was made; a column added later is **not captured** until a second capture instance exists | the captured column list against `sys.columns` | blocker `capture_instance_stale` naming the columns; **C8's poll of the live structure is what finds it later** (section 3) |
| User | `db_datareader` on the database, membership of the gating role of each capture instance (or no gating role), `VIEW DATABASE STATE` (and `VIEW SERVER STATE` where the connector needs it **[Needs verification]** X2) | `sys.fn_my_permissions`, `IS_MEMBER` | blocker `privilege_missing` |
| Retention | the cleanup job's retention (default 4,320 minutes, three days) and its schedule; the capture job's polling interval (default 5 s) | `msdb.dbo.sysjobs` and `cdc.cdc_jobs` | headroom of section 11 |
| Position and lag | `sys.fn_cdc_get_min_lsn(<instance>)` and `sys.fn_cdc_get_max_lsn()`, mapped to time by `sys.fn_cdc_map_lsn_to_time`; the capture job's latency is the floor of the mirror's lag | read at every keeper pass | metric `kingres_cdc_source_lag_seconds`; alert if the capture job is not running |
| What cannot be carried | tables without a key, `sql_variant`, `hierarchyid`, spatial types and `xml` unless acknowledged (section 10), computed columns **[Needs verification]**, tables of memory-optimised kind, a `TRUNCATE` (SQL Server refuses it on a CDC table) | the catalog | refused or acknowledged |
| The snapshot | a schema lock per table for the schema read, snapshot isolation if the database allows it, else a lock level set by the isolation mode | printed | `snapshot_locks:sqlserver` |
| Writes to the source | none by the product; the signal table if used | printed | `signal_table_writes:<table>` |

### Oracle (19c, 21c, 23ai; LogMiner; non-CDB, and CDB with a PDB)

| Item | Required **[G]** | Preflight check | If not |
|---|---|---|---|
| Archived log | `ARCHIVELOG` mode, enough fast recovery area and an archived-log deletion policy that keeps the logs the mirror needs | `v$database.log_mode`, `v$recovery_file_dest`, `v$archived_log` | blocker `archivelog_off` (the product cannot switch it on: it needs a restart of the source) |
| Supplemental logging | minimal at the database level, and **all columns** (database level or per table), so that the old image is complete | `v$database.supplemental_log_data_min` and `_all`, `dba_log_groups` | blocker `supplemental_logging_missing` with the statements |
| Container | a CDB with the PDB named in the connection, or a non-CDB; the common user for a CDB's root and a local user for the PDB as the connector needs | `SYS_CONTEXT('USERENV','CON_NAME')`, `v$pdbs` | blocker `container_unsupported` |
| User | the connector's list of privileges (session, set container, select on the tables and on the `V_$` views of LogMiner, `LOGMINING`, `EXECUTE` on `DBMS_LOGMNR` and `DBMS_LOGMNR_D`, `SELECT ANY TRANSACTION`, `FLASHBACK ANY TABLE`, `CREATE TABLE` in its own schema) | `session_privs`, `dba_tab_privs`, `dba_sys_privs`, `role_sys_privs` | blocker `privilege_missing` naming each |
| **Writes to the source** | **the connector creates one table in its own schema and writes to it (a flush table, so that LogMiner sees the redo)** and, with the catalog strategy that tracks DDL, puts the dictionary into the redo logs **[Needs verification]** X4; this is the one connector that writes by itself, so it is an acknowledgement item of the preflight, `connector_writes:oracle`, and the table's name and size are printed | printed | acknowledgement required |
| LOB columns | `CLOB`, `NCLOB`, `BLOB` are not carried by LogMiner in the default setting (the value is `unavailable` in an update) and a LOB mode exists that is limited **[Needs verification]** X4 | the column types | **blocker `lob_columns_present`** unless the column is **excluded** (acknowledged `column_excluded:<table.column>`; the target table lacks it) or the trial X4 shows the LOB mode correct (question P25-2) |
| What cannot be carried | `LONG`, `LONG RAW`, `XMLTYPE`, `BFILE`, object types, nested tables, `VARRAY`, virtual columns unless excluded; tables without a key | the catalog | refused |
| Retention | archived logs stay until the deletion policy or the recovery area's pressure removes them; no setting is "retention" as such | `v$archived_log` (`deleted`, `completion_time`) and the oldest log that covers the committed SCN | the headroom of section 11; `short_retention` |
| Structure changes | with the online catalog (the default strategy) the connector does not track DDL; **C8's poll of the live structure** is the detection, with the window of `cdc.structurePollSeconds` **[Needs verification]** X4 | the trial: a DDL during a stream under each strategy | the window is said in the guide |
| RAC and the standby | RAC nodes are listed by the administrator; mining a physical standby is not offered | `v$instance` | note, or blocker |
| The snapshot | a flashback query as of an SCN: the undo must cover the snapshot's duration (`ORA-01555` otherwise); table locks are not taken | `undo_retention`, the estimate | `snapshot_too_long` |
| Driver | `ojdbc` of the source's major, **supplied by the user**, `ojdbc8` for 19c and `ojdbc11` for 21c and later **[Needs verification]** | section 12 | blocker `driver_missing` |

### DB2 (LUW 11.5 and later; SQL Replication capture, ASN)

| Item | Required **[G]** | Preflight check | If not |
|---|---|---|---|
| Edition | Db2 for Linux, Unix and Windows; **not** Db2 for z/OS or for i | the version and `SERVICE_LEVEL`, `ENV_INST_INFO` | blocker `edition_unsupported` |
| The capture | the ASN capture program (`asncap`) is running and the source tables are registered with `DATA CAPTURE CHANGES` and capture (change data) tables; Debezium ships SQL that sets this up with the `ASNCDC` schema (`ADDTABLE`, `REMOVETABLE`, the service procedures) **[Needs verification]** X6; **the product never runs them** (they make objects on the source) | the control tables (`ASN.IBMSNAP_REGISTER`, `ASN.IBMSNAP_CAPPARMS`, the `ASNCDC` objects) and the capture program's status (`ASNCDC.ASNCDCSERVICES('status', ...)` is a call that does not change state) | blocker `capture_not_running` or `table_not_registered` per table, with the statements |
| Logging | archive logging on the database (`LOGARCHMETH1`) **[Needs verification]** | `GET DB CFG` through `SYSIBMADM.DBCFG` | blocker |
| User | `SELECT` on the capture tables and the source tables, `EXECUTE` on the `ASNCDC` procedures it calls | `SYSIBMADM.PRIVILEGES`, `SYSCAT.TABAUTH` | blocker |
| Retention | the capture's `RETENTION_LIMIT` (minutes; default 10,080, seven days) prunes the change data tables whether or not they were read | `ASN.IBMSNAP_CAPPARMS`, the oldest row of the change data table | headroom of section 11 |
| Position and lag | the capture's commit sequence (`IBMSNAP_COMMITSEQ`) and the capture's own monitor tables | read at every pass | metric; alert if the program is not running |
| What cannot be carried | tables without a key, XML, user-defined and structured types, `ROW`/`ARRAY` types, LOBs in the change data **[Needs verification]**, a key update that the capture records as one change (the old key then is not known) **[Needs verification]** | the catalog | refused, acknowledged or noted |
| The snapshot | table locks as the isolation of the connector's snapshot sets; the estimate | printed | `snapshot_locks:db2` |
| Driver | IBM `jcc` (`db2jcc4.jar`), **supplied by the user** | section 12 | blocker `driver_missing` |

### PostgreSQL (15 to 19; native)

As phase 24's incoming preflight (section 11 there): `wal_level = logical`, a role with `REPLICATION` and `SELECT`, ownership of the tables or a publication made by the source's own administrator that the preflight checks (a filter, a column list or a missing action is a blocker), free slots, `wal_sender_timeout` and
`max_slot_wal_keep_size` shown. **What a permanent mirror adds**: the slot lives for months, so phase 24's R8 caps (`maxRetainedWalBytes`, the free fraction of the source's WAL device is outside the cluster and cannot be read by this phase, so the cap alone protects) are the only protection of the source's disk and the mirror uses the alert `cdcSlotBehind` at 50 and 100 percent of the cap; **a source failover** loses the slot unless the source made it a failover slot (PostgreSQL 17 and later with the standbys set up, phase 24's consequence 5) and ends the mirror with `position_lost`; the logical message watermark (section 7) needs `EXECUTE` on `pg_logical_emit_message` (X8).

## 10. Type mapping

**The rule (C7).** A column is mapped by one table per kind. The outcomes are **carried** (the target type holds every value of the source type and the text round-trips: nothing to say), **acknowledged** (the mapping can change some value; the request must name the item `type:<table.column>:<code>` and the console shows the
value that changes, with an example), **refused** (the table cannot be mirrored unless the column is excluded where the kind allows excluding it, `column_excluded:<table.column>`, in which case the target table lacks the column and the report says so). Every kind has the **canary** (C7): literals of the types of the selected tables are read through the connector and compared with the expected text
before the first event. The tables below are **the writer's proposal from general knowledge [G]** and **[Needs verification]** by trial X7 (a table of every type with edge values per kind, run through the connector of the pinned line and compared by the canonical text and by a checksum); a mapping that the trial contradicts is corrected here.
Every target text type is `varchar(n)` or `text` in a database of encoding UTF8 (`encoding_not_utf8` otherwise); a character that is not valid Unicode or a NUL stops the mirror at that row (C7).
The settings that the connector needs so that no value changes are in the closed list of section 8 (strings for decimals and intervals, the finest time precision, hex for bytes); a setting that turns a decimal into a `double` is not in the list.

### MySQL and MariaDB

| Source type | Target | Value change? | Outcome |
|---|---|---|---|
| `TINYINT`, `SMALLINT`, `MEDIUMINT`, `INT` | `smallint`, `smallint`, `integer`, `integer` | no (a `TINYINT UNSIGNED` fits `smallint`) | carried |
| `INT UNSIGNED` | `bigint` | no | carried |
| `BIGINT UNSIGNED` | `numeric(20,0)` | no (widened) | carried; the note says the column is not an integer type any more |
| `TINYINT(1)` | `smallint` | no (the source's boolean alias is a number) | carried, note |
| `DECIMAL(p,s)` | `numeric(p,s)` | no | carried |
| `FLOAT`, `DOUBLE` | `real`, `double precision` | no when the text round-trips (the text of a `FLOAT` is that of a 4-byte float, not of the double it widens to) | carried; **[Needs verification]** X7 |
| `BIT(n)` | `bit(n)` | no | carried |
| `YEAR` | `smallint` | no | carried, note |
| `DATE` | `date` | **yes for `0000-00-00` and for a month or day of 0** (PostgreSQL cannot hold them) | refused for such a value found at the start (the preflight counts them); where `sql_mode` allows them (`NO_ZERO_DATE` and `NO_ZERO_IN_DATE` absent) the request needs `type:<col>:mysql_zero_date`, which makes the value `NULL` for a nullable column and `0001-01-01` for a not null one **[Needs verification]** X7 (what the connector really does) |
| `DATETIME(p)` | `timestamp(p)` | no (no zone); **a driver that shifts the value by the client's zone changes it**: the connector's time zone setting and the canary exist for this | carried; the zero date as above |
| `TIMESTAMP(p)` | `timestamptz(p)` | no (the instant, in UTC) | carried |
| `TIME(p)` | `interval` | no (a MySQL `TIME` runs from -838:59:59 to 838:59:59, which `time` cannot hold) | carried, note |
| `CHAR(n)`, `VARCHAR(n)` | `varchar(n)` (a `CHAR` is **not** mapped to `char(n)`: the padding semantics differ) | no | carried; **a collation note**: MySQL's usual collations are case-insensitive and ignore trailing spaces, PostgreSQL's `varchar` is not: the keys and unique indexes of the target are more permissive than the source's, the data is the same |
| `TINYTEXT` to `LONGTEXT`, `ENUM`, `SET` | `text` (an `ENUM` or `SET` is stored as its text; the order and index are lost) | no value; the **meaning of the order** is lost | carried, note |
| `BINARY`, `VARBINARY`, `TINYBLOB` to `LONGBLOB` | `bytea` | no | carried |
| `JSON` | `jsonb` | the text form changes (key order, spacing: MySQL keeps a normalised binary form and `jsonb` another) | carried, note |
| `GEOMETRY` and the spatial types | `bytea` of the connector's form | yes (a form of its own) | refused; `type:<col>:as_bytes` acknowledges a `bytea` column |
| Character sets other than UTF-8 | converted to UTF-8 by the driver | **yes if a byte is not valid in its declared set** (a Latin-1 column that holds UTF-8 bytes is read as Latin-1 text) | note; the canary reads a literal of each character set the tables use |
| Generated columns | stored: an ordinary column with the stored value; virtual: refused unless excluded **[Needs verification]** X1 | | |

### SQL Server

| Source type | Target | Value change? | Outcome |
|---|---|---|---|
| `tinyint`, `smallint`, `int`, `bigint` | `smallint`, `smallint`, `integer`, `bigint` | no | carried |
| `bit` | `boolean` | no | carried |
| `decimal`/`numeric(p,s)` | `numeric(p,s)` | no | carried |
| `money`, `smallmoney` | `numeric(19,4)`, `numeric(10,4)` | no **if the connector sends the exact decimal**; as a `double` it would change (the reason for the string mode of C7) | carried; **[Needs verification]** X7 |
| `float(n)`, `real` | `double precision` (`n > 24`), `real` | no | carried |
| `datetime` | `timestamp(3)` | no for the value the source shows (its internal tick of 1/300 s is shown as .000, .003 or .007) | carried, note |
| `smalldatetime` | `timestamp(0)` | no | carried |
| `datetime2(p)` | `timestamp(p)` for `p <= 6`; **`p = 7`** (100 ns) | **yes for `p = 7`: PostgreSQL holds microseconds, so the last digit is truncated** | `p = 7` needs `type:<col>:datetime2_7_truncated` |
| `time(p)` | `time(p)` (`p = 7` as above, `time_7_truncated`) | as above | |
| `date` | `date` | no | carried |
| `datetimeoffset(p)` | `timestamptz(p)` | **yes: the instant is kept, the source's own offset is not** (`10:00 +05:30` reads back as the same instant in UTC); `p = 7` as above | needs `type:<col>:offset_dropped` |
| `char`, `varchar`, `nchar`, `nvarchar` (`n` or `max`), `text`, `ntext` | `varchar(n)` or `text` | no (the driver gives Unicode; a collation's code page is converted) | carried |
| `binary`, `varbinary`, `image` | `bytea` | no | carried |
| `uniqueidentifier` | `uuid` | no (the text form is the same; the sort order differs) | carried, note |
| `xml` | `text` | the form is the text the source gives | carried, note |
| `rowversion` (`timestamp`) | `bytea` | no, but it changes at every update of the source row and is of no use to a reader | carried, note: exclude it |
| `sql_variant`, `hierarchyid`, `geography`, `geometry` | none, or `bytea` of the driver's form | yes | refused; `as_bytes` for the last three |

### Oracle

| Source type | Target | Value change? | Outcome |
|---|---|---|---|
| `NUMBER` without precision | `numeric` | no, because the connector sends the exact text (the option of section 8; a `double` or a "variable scale" structure would change or lose it) | carried |
| `NUMBER(p,0)` | `smallint` (`p <= 4`), `integer` (`p <= 9`), `bigint` (`p <= 18`), else `numeric(p,0)` | no | carried |
| `NUMBER(p,s)` with `s > 0` | `numeric(p,s)` | no | carried |
| `NUMBER(p,s)` with `s < 0` (rounds to tens, hundreds) | `numeric(p,s)` (PostgreSQL 15 and later accept a negative scale) | no (the source rounds on write) | carried |
| `FLOAT(b)` | `numeric` (it is a decimal of binary precision `b`) | no | carried |
| `BINARY_FLOAT`, `BINARY_DOUBLE` | `real`, `double precision` | no (NaN and infinities are held) | carried |
| **`DATE`** | **`timestamp(0)`, never `date`**: an Oracle `DATE` has a time of day to the second | no | carried; the note says it |
| `TIMESTAMP(p)` | `timestamp(p)` for `p <= 6`; `p` 7 to 9 | **yes for `p > 6`: truncated** | `type:<col>:timestamp_over_6` |
| `TIMESTAMP(p) WITH TIME ZONE` | `timestamptz(p)` | **yes: the instant is kept, the source's zone or offset is not** | `type:<col>:zone_dropped` |
| `TIMESTAMP(p) WITH LOCAL TIME ZONE` | `timestamptz(p)` | no (the instant; the session zone is UTC, C7) | carried |
| `INTERVAL YEAR TO MONTH`, `INTERVAL DAY TO SECOND` | `interval` from the connector's ISO form | no **only if the connector sends the exact duration** (its numeric form approximates a year as 365.25 days, X7) | carried when X7 passes, else refused |
| `VARCHAR2(n)`, `NVARCHAR2(n)`, `CHAR(n)`, `NCHAR(n)` | `varchar(n)` (the padded value of a `CHAR` is kept as it is) | no; **in Oracle an empty string is `NULL`**, which is what is carried | carried, note |
| `CLOB`, `NCLOB`, `BLOB` | `text`, `text`, `bytea` | the values are `unavailable` in an update unless the LOB mode is on (section 9) | **blocker** unless the column is excluded or the LOB mode passed X4 |
| `RAW(n)` | `bytea` | no | carried |
| `ROWID`, `UROWID` | `varchar` | no | carried, note |
| `LONG`, `LONG RAW`, `XMLTYPE`, `BFILE`, object, collection and `ANY` types | none | | refused |
| Names | `lower` by default (`CUSTOMERS` to `customers`); a quoted mixed-case name is kept with `exact`; a collision is a blocker | | |

### DB2 (LUW)

| Source type | Target | Value change? | Outcome |
|---|---|---|---|
| `SMALLINT`, `INTEGER`, `BIGINT` | `smallint`, `integer`, `bigint` | no | carried |
| `DECIMAL(p,s)` (p up to 31) | `numeric(p,s)` | no | carried |
| `REAL`, `DOUBLE`, `FLOAT` | `real`, `double precision` | no | carried |
| **`DECFLOAT(16)`, `DECFLOAT(34)`** | `numeric` | **yes for special values** (`NaN` and `Infinity` are held; a signed zero and a signalling NaN are not) and for a value whose exponent is outside `numeric`'s range | needs `type:<col>:decfloat` (the preflight scans the table for special values at the start; a later one stops the mirror at that row) |
| `DATE`, `TIME` | `date`, `time(0)` | no | carried |
| `TIMESTAMP(p)` | `timestamp(p)` for `p <= 6`; up to 12 at the source | **yes for `p > 6`: truncated** | `type:<col>:timestamp_over_6` |
| `CHAR`, `VARCHAR`, `LONG VARCHAR`, `CLOB` | `varchar(n)` or `text` | no if the database's code set is Unicode; **a non-Unicode code page is converted by the driver and an unmappable byte is substituted** | carried for a Unicode database; `type:<col>:codepage` otherwise |
| **`GRAPHIC(n)`, `VARGRAPHIC(n)`, `DBCLOB`** | `varchar(n)`, `text` | the length counts **double-byte code units** at the source: a character outside the basic plane takes two, so `n` units hold at most `n` characters, and the target, counted in characters, is never shorter; a code page that is not Unicode as above | needs `type:<col>:graphic_length` as a note of the semantics (no value changes in a Unicode database) |
| `CHAR/VARCHAR ... FOR BIT DATA`, `BINARY`, `VARBINARY`, `BLOB` | `bytea` | no | carried |
| `BOOLEAN` | `boolean` | no | carried |
| `XML`, structured, `ROW`, `ARRAY`, `DISTINCT` types | none | | refused |

### PostgreSQL (native source)

The structure is made from the source's own catalog by the phase 24 path (`pg_dump`, the normaliser, the shape grammar), so a column has the **same type** on the target; the refusals are phase 24's (the types of an extension the target lacks, `REPLICA IDENTITY FULL`, unlogged tables, column lists and row filters) and the fixed formats of its rule R17 apply.

### Character sets and time zones, once

The connections of the runner are UTF-8 and UTC, the JVM runs with `-Duser.timezone=UTC -Dfile.encoding=UTF-8`, and the canary checks a literal with a non-ASCII character of each plane and a timestamp on both sides of a daylight-saving change for every kind that has a zone. The target must be UTF8; a mirror to a database of another encoding is refused.
No mapping converts a zone by the source's session setting.

## 11. Source log retention and the loud stop

**What the product can and cannot do (said first).** For PostgreSQL the slot holds the log, and phase 24's caps decide when the slot is dropped. For the four Debezium kinds **nothing holds the log**: the source purges it by its own rules and the mirror finds out when it asks for a position that is gone. The product cannot change a source's retention (it writes nothing there), so it **measures, warns, and stops loudly**.

**Headroom.** For each kind the keeper reads, at the preflight and every `cdc.retentionPassSeconds` (default 300), through the runner's own read-only connection (a `Retention` frame; the PostgreSQL slot is read by the native reader), the time of the **oldest log the source still has** and the
time of the committed position (`commitTime` of the last applied transaction or heartbeat); the headroom is the difference. Per kind: MySQL and MariaDB: the oldest binary log's time (`SHOW BINARY LOGS` and the file's first event time, or the oldest GTID still present, against `gtid_purged`); SQL Server: `sys.fn_cdc_get_min_lsn` mapped to time; Oracle: the completion time of the oldest archived log that is not deleted (`v$archived_log`); DB2: the oldest row of the change data table;
PostgreSQL: the slot's `restart_lsn` and the retained bytes against the cap. The **retention** itself (the source's setting) is read too, and `cdc.retentionMinSeconds` (default 86400, one day) is the floor under which the preflight asks for the acknowledgement `short_retention:<seconds>`.

**Alerts**: `cdcRetentionRisk` (warning) when the headroom is under 50 percent of the retention, critical under 20 percent; the Mirrors page shows the figure and what to do (resume the mirror, raise the source's retention, which the product cannot do). A **paused** mirror's clock is the same; a mirror that has been paused longer than the retention **will be** lost.

**The loud stop.** A runner that is started from the committed position and cannot find it (or a connector that reports the position missing, G3) ends with a code the runner maps to `position_lost`; the keeper sets the mirror `broken` with `position_lost`, **drops nothing on either side and applies nothing**, raises `cdcRetentionLost` (critical), and the console offers
**`resnapshotCdcMirror`** with the confirmation text, the estimate of the copy and the statement of what readers of the tables will see (section 6). Nothing resumes from a later position by itself and no connector option does (C9). The connector's own check is of the **position**, not of the tables: a source that lost the log of tables that are not in the mirror is not a loss.
**What a heartbeat buys** (E10): an idle source's position keeps moving, so a mirror whose source is quiet is not made `position_lost` by log rotation alone. **What it does not buy**: a mirror that is paused or slow while the source is busy.

## 12. Licences

Every statement here is **[G]**; the column "check" names who must confirm it before the first package is built (build step 0); **nothing is shipped whose check is open**. The product's own code is AGPL-3.0-only; the runner (Java, written for this project) carries the same header.

| Component | Licence **[G]** | Role | Shipped in the optional package? | Check |
|---|---|---|---|---|
| Debezium core, the embedded engine, the connectors for MySQL, MariaDB, SQL Server, Oracle, Db2 | Apache-2.0 | the readers | **yes** | L1: read the licence files of the pinned line; Apache-2.0 may be combined into a work under AGPL-3.0 (the combined work is then AGPL) |
| Kafka Connect API and the libraries the engine needs (Jackson, SLF4J, the common part of the Kafka clients and others) | Apache-2.0 and similar permissive | libraries | yes | L1: the **software bill of materials** of the lock file lists every jar with its licence, generated at build and checked against an allow-list (Apache-2.0, MIT, BSD only; **EPL-2.0 is not on the list**: it is not compatible with the GPL family unless the component declares the secondary-license notice, and a jar loaded in the runner's JVM is one combined work with the AGPL runner, modified or not; a component under it is decided case by case with the owner) |
| `mysql-binlog-connector-java` (the binlog reader) | Apache-2.0 | MySQL and MariaDB reading | yes | L1 |
| Microsoft JDBC Driver for SQL Server | MIT | SQL Server | **yes** | L2 |
| MariaDB Connector/J | LGPL-2.1-or-later | MariaDB | **yes if** L3 allows | L3: the LGPL terms for a separate, replaceable jar; the notice and the offer of the source |
| **MySQL Connector/J** | GPL-2.0 **with the Universal FOSS Exception** | MySQL | **not shipped until L4 is settled** | L4: whether the exception covers a combined work under AGPL-3.0 (the exception lists the licences it covers; whether AGPL-3.0 is among them was not checked); the owner's choice is P25-3 |
| Oracle `ojdbc` | Oracle licence; recent Maven Central builds carry the Oracle Free Use Terms and Conditions, which may allow redistribution under conditions | Oracle | **no (D3): supplied by the user** | L5: a legal reading may change the decision; until then it is user-supplied |
| IBM Db2 JDBC driver (`jcc`) | IBM licence, not redistributable | DB2 | **no: supplied by the user** | L6 |
| The Java runtime | OpenJDK builds: GPL-2.0 with the Classpath Exception (a vendor build such as Eclipse Temurin the same) | the JVM | **the distribution's own package is a dependency, not shipped by us**; the image variant installs the same distribution package (question P25-4) and so ships a GPL-2.0 with Classpath Exception runtime: the offer of its source is the project's obligation, as for the rest of the image | L7 and P6: the package names per platform |

**What can be shipped with an AGPL-3.0 product.** Permissive and Apache-2.0 jars (an AGPL combined work may include them); the JRE as a **separate package** under the distribution's own licence (an aggregate on the same medium, not a combined work); an LGPL jar as a separate, replaceable file (L3). **What is not shipped**: a jar whose licence forbids redistribution (Oracle's and IBM's, by the owner's decision D3) and the MySQL driver until L4. The runner's `NOTICE` and the package's `copyright` file list every shipped component with its licence and the source or its URL, and the packages carry the SBOM.

**Drivers the user supplies: how the package finds them and how their checksum is recorded.**

1. The package owns a directory `/opt/kingres-cdc/drivers/<kind>/` (in the root-owned tree of the package, **not** below the unit's state directory: a directory owned by `kingres-cdc` would let that user rename or replace the root-owned entries inside it) (`oracle`, `db2`, and `mysql` when P25-3 says so), **owned by root, mode 0755, files 0644**: the runner (user `kingres-cdc`) can read it and cannot change it, and `kingresd` (user `kingres`) cannot change it either. A file that `kingresd` could write would let a SQL superuser of the cluster (who runs as the service user) put code on the runner's classpath, and the runner holds the source's credentials; so there is **no upload through the console or the REST API** (the owner's rule that the service gets no new privilege).
2. The administrator, on each server (the leader may be any), runs the package's **root-run script** `kingres-cdc-driver add --kind oracle /path/ojdbc11.jar [--sha256 <expected>]`: it checks that the file is a ZIP with a Java manifest, **never runs or loads it**, compares the SHA-256 with the one the administrator typed if given, copies it with root ownership, and appends `{file, size, sha256, implementationVersion, addedAt}` to `/opt/kingres-cdc/drivers.manifest` (root-owned, 0644: the runner and `kingresd` can read it and nobody but root can change it). `remove` and `list` exist. The script is run by no unit and never by `kingresd`.
3. `kingresd` **reads the manifest** of every server (through the internal call of section 17) and shows each server's drivers, digest and version; the alert `cdcDriverMissing` is raised for a server that lacks a driver that a mirror's kind needs, and `cdcDriverDiffers` when the digests of a kind differ between servers.
4. A mirror **records the digest** of the driver it was started with (`cdc_mirror.driver_digest`); a start, or a restart of the runner, on a server whose driver has another digest is refused with `driver_changed` until an administrator acknowledges it (`confirmCdcDriver`, audited), because a changed driver changes what the connector does.
5. The runner loads **only** the jars of the connector's own directory, the drivers' directory of its kind and its own lock file's jars, by absolute path (no wildcard, no `ext` directory, no URL).

## 13. Packaging and process

### The optional package

A new optional package **`kingres-cdc`** (Debian) and **`kingres-pg<major>-cdc`** (RPM, on each of the four targets el9, el10, fc44 and fc45), the same version and revision as the main package and depending on it at the exact version (ADR 0042 decision 2), **installed with it as one set** by the helper (ADR 0046): the helper never installs one file of a set alone and never removes an optional package as a side effect (F14).
**It is the first optional package that ships**, because the split of phase 16 was moved to a later release (F14): so this phase **relies on the split being built for it**, which is a task of this phase if phase 16's later increment has not done it (build step 3), with `packages.manifest` and `split-packages.sh` as the starting point.
The package alone, with the feature off, does nothing: it installs files and an inert socket unit (C1).

| Content | Where | Owner and mode |
|---|---|---|
| The runner and its connectors' jars (from the lock file) | `/opt/kingres-cdc/lib/` | root, 0755 / 0644 |
| The launcher `kingres-cdc-runner` (a short script that runs `java` with fixed options from the file below) | `/opt/kingres-cdc/bin/` | root, 0755 |
| `kingres-cdc-driver` (root-run, section 12) and its manual page | `/opt/kingres-cdc/bin/` | root, 0755 |
| The configuration `cdc-runner.conf` (heap, extra JVM options; not a secret) | `/etc/kingres/cdc-runner.conf` | root, 0644 |
| The units `kingres-cdc.socket`, `kingres-cdc@.service` and a drop-in directory | `/usr/lib/systemd/system/` (Debian: `/lib/systemd/system/`) | root |
| The state directory (schema history, nothing secret) | `/var/lib/kingres-cdc/state/` (the unit has `StateDirectory=kingres-cdc/state`, so systemd leaves `/var/lib/kingres-cdc` itself owned by root **[Needs verification]** X10) | `kingres-cdc` |
| The drivers the user supplies and their manifest | `/opt/kingres-cdc/drivers/<kind>/`, `/opt/kingres-cdc/drivers.manifest` | root, 0755 / 0644 |
| The user and group `kingres-cdc`, no login, no home | created by the package's `preinst` | system user |
| `NOTICE`, `copyright`, the SBOM, the lock file | `/usr/share/doc/kingres-cdc/` | root |

**Platform JRE dependency.** Debian and Ubuntu: `openjdk-21-jre-headless` (or another package that provides at least 21); RPM: `java-21-openjdk-headless`; both a hard dependency of the package, never bundled (question P25-4 is whether to bundle instead). Which release of each platform has Java 21 in its own repository is **[Needs verification]** P6 (the Debian package is built on Ubuntu 24.04, which has it; Debian 12 has 17 and a backport; el9, el10, fc44 and fc45 have 21 **[G]**); where a platform lacks it the package says so and the platform is listed as unsupported for this package, never given a silently bundled JRE.
**The image variant**: a third tag per major, `kingres:<version>-pgNN-cdc` (and `latest-pgNN-cdc` on Docker Hub, the project's rule), built from the plain image plus the same package and the distribution's JRE; the existing plain and full tags are unchanged. Under the Kubernetes chart it is not used in the first release (section 22).

### The units: socket activation, no new privilege (F3)

```
kingres-cdc.socket                           kingres-cdc@.service
  ListenStream=/run/kingres-cdc/runner.sock    RefuseManualStart=yes
  SocketUser=root  SocketGroup=kingres         User=kingres-cdc  Group=kingres-cdc
  SocketMode=0660  DirectoryMode=0755          StandardInput=socket  StandardOutput=socket   (the connection is fd 0 and fd 1)
  Accept=yes  RemoveOnStop=yes                 ExecStart=/opt/kingres-cdc/bin/kingres-cdc-runner
  MaxConnections=<2 x cdc.maxMirrors>          StateDirectory=kingres-cdc/state  StateDirectoryMode=0700
  MaxConnectionsPerSource=<the same>           (the sandbox below)
```

**How `kingresd` starts, stops and supervises the runner without a new privilege.** To **start** a runner it connects to the socket (the group `kingres` may, F3): systemd starts one instance of the template, **a JVM per mirror**, as the user `kingres-cdc`, and the accepted connection is the instance's standard input and output (`StandardInput=socket`), so the JVM reads and writes the frames on `System.in` and `System.out` with no special channel API
(**[Needs verification]** J1; the alternative is the JDK's inherited channel, J2 for the peer's credentials; the fallback if neither works is a launcher of a few lines in the package). To **stop** it closes the connection (the runner exits on end of file). To **supervise** it reads the `Alive` frames and the state of the connection; systemd's own `Restart=` is **not** used (the keeper decides, with the backoff and the count of section 8).
No `systemctl` call, no D-Bus call, no polkit rule, no `sudo`, no capability, and **no change to `kingres.service`**: the runner's directories are not below `/var/lib/kingres`, so the sandbox of the service stays as it is (F2).
**What must not be done**: starting the unit by `systemctl` from `kingresd` (a new privilege), putting the runner under `kingres.service` (it would share the service's access and its restart), or writing the runner's files below `/var/lib/kingres` (a SQL superuser, who runs as the service user, could change them).

**The sandbox of `kingres-cdc@.service`** (a design to be checked by trial X10 with a real JVM and every connector, since Java needs a few things that a plain service does not):

```
NoNewPrivileges=yes       CapabilityBoundingSet=        AmbientCapabilities=
ProtectSystem=strict      ProtectHome=yes               PrivateTmp=yes        PrivateDevices=yes
ProtectKernelTunables=yes ProtectKernelModules=yes      ProtectKernelLogs=yes ProtectControlGroups=yes
ProtectClock=yes          ProtectHostname=yes           ProtectProc=invisible ProcSubset=pid
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
RestrictNamespaces=yes    RestrictRealtime=yes          RestrictSUIDSGID=yes  LockPersonality=yes
SystemCallArchitectures=native   SystemCallFilter=@system-service   SystemCallErrorNumber=EPERM
MemoryDenyWriteExecute=no   (the JVM's JIT needs a writable and executable mapping, as PostgreSQL does in the service's unit)
IPAddressDeny=127.0.0.0/8 ::1/128 169.254.0.0/16 fe80::/10 224.0.0.0/4 ff00::/8 0.0.0.0/8
IPAddressAllow=   (empty; an administrator's drop-in may allow the source's network and deny the rest: the guide gives it)
ReadWritePaths=   (the state directory only)    ReadOnlyPaths=/opt/kingres-cdc /etc/kingres/cdc-runner.conf (the drivers tree included)
InaccessiblePaths=/var/lib/kingres /etc/kingres /run/kingres   (the service's data, configuration and sockets)
Slice=kingres-cdc.slice (MemoryMax for all runners together, below)   MemoryMax=<heap + 512M>   TasksMax=512   LimitNOFILE=8192   LimitCORE=0   OOMScoreAdjust=300   TimeoutStopSec=30   KillMode=control-group   UMask=0077
```

The runner's JVM options are fixed by the launcher from `cdc-runner.conf`: `-Xmx<cdc.runnerHeapMB>m` (default 512), `-XX:+ExitOnOutOfMemoryError`, `-XX:-UsePerfData`, `-Djava.io.tmpdir=<state>/tmp`, `-Duser.timezone=UTC`, `-Dfile.encoding=UTF-8`; no remote debug, no JMX, no agent, no credential in any option. **The address filter is stronger than the service's** (F2); what it does **not** keep out is a private address of the cluster's own servers (a name that resolves there would be reached with the source's credentials, which the cluster's PostgreSQL does not accept); phase 24's R3 in `kingresd` refuses those at the preflight and at every start, and the residual is stated in the guide. **The filter does not keep a compromised JVM or a hostile driver jar (installed by root, so trusted) from sending data and credentials to a public address**: the guide says so, and the preflight prints the exact `IPAddressAllow` drop-in for the source's address, recommended for every source outside the cluster's network. **Memory**: `kingres-cdc.slice` carries one `MemoryMax` for all runners together, and the start of a runner is refused with `runner_memory_unavailable` when the free memory of the server does not hold its heap plus the margin, so `cdc.maxMirrors` cannot take a database server's memory.

**Upgrades of the optional package (phase 19).** The package is in the set (ADR 0046), so a cluster upgrade installs the new runner with the main package; the postinst of the main package restarts `kingres.service`, which closes every connection to the socket, which ends every runner, and the keeper starts each one from its committed position on the new jars (the package unpacks its files before the postinst restarts the service, so a running runner may meet new jars on disk and fail on a lazily opened class; it then exits, and the restart from the committed position is safe, so this is not claimed to be impossible). A mirror is therefore **interrupted for the length of the restart and of the runner's start** (seconds) and is never re-snapshotted by an upgrade.
In a **mixed** state (servers at two versions, a leader change in the middle) the `Hello` frame's protocol version must match; a mismatch is `runner_incompatible` and the mirror waits (`paused`, the reason named) until the set is uniform (the alert `packageSetDiffers` already says so, F13); the stop state of phase 19 may last days, during which the source's retention is the clock (section 11), and the console says so. Phase 19's preflight is asked to name an active mirror as a warning, as it is asked for a transfer in phase 24. **A mirror never blocks an upgrade** (C14).
**Removal** of the package with a mirror active: the `prerm` refuses only if a runner process is running (a package script cannot see the system database); the console shows `package_missing` for a server whose package is gone, and the mirror waits on a server that has it.

### The build of the runner

The project runs no build service and uses no hosted CI. The runner is built on a developer's machine (and by the release script) with a **JDK 21 and a build tool** (the writer proposes Maven with an offline repository checked by a **lock file** of every jar and its SHA-256; Gradle's dependency locking is the alternative; **[Needs verification]** build step 0 chooses one and measures the build time and the reproducibility, as `check-reproducible.sh` does for the RPMs). The JDK and the tool are pinned with checksums in `packaging/build/versions.env` beside Go and Node.
The runner's own tests (a protocol test against a fake connector, the property builder, the CCE conversion) run on the developer's machine; the connector trials (X1 to X6) need the databases in containers and run there as the cluster tests do. The package build takes the jars from the lock file (never from a repository without a checksum) and generates the SBOM.

## 14. Pieces and data model

### Pieces and where they live

| Piece | Where | What it is |
|---|---|---|
| The CCE and the applier core | `kingres/control-plane/internal/cce` (new), `internal/applier` (new; **phase 24's applier is built as this package**, F1) | The types of section 4, `cce.Source`, the position kinds and their `covered` and `advance`, the applier core of section 5 with its `ProgressStore` interface (phase 24's table and this phase's table are two implementations) |
| The mirror service and keeper | `internal/cdc` (new) | The records, the state machines, the keeper (a job of the leader, `scheduler.Add`, F5), the goroutines it owns while it leads (applier, observer, runner supervisor), the guard, the audit, the retention and structure polls |
| The native PostgreSQL adapter | `internal/pgoutput` and `internal/transferconn` (phase 24's, new) | Phase 24's receiver, producing CCE; the watermark messages (section 7) and the `readRow` (E5) are added here |
| The mapper | `internal/cdc/mapper` (new) | The type tables of section 10 as data, with golden-value tests; the only place that decides a value |
| The runner client | `internal/cdc/runnerclient` (new) | The socket client of section 8, in the manner of `internal/helperclient` (F3) |
| The runner | `kingres/cdc-runner/` (new, Java) | Section 8; its own `README`, lock file, tests and licence header |
| The package | `kingres/packaging/deb`, `rpm`, `docker`, `build` (changed, additive) | Section 13 |
| The credential store | `internal/secretstore` (**used**, F4) | The secret kinds `cdc-source` (password, client key and certificate, root certificate of one source) added here |
| The contract, CLI and console | `kingres/api/openapi.yaml`, `internal/api`, `internal/httpapi`, `internal/cli`, `kingres/web` | Sections 16, 20 and 19 |
| The extension | none | **No change** (F16) |

### The system database (one migration, NNNN_p25_cdc)

One migration, **NNNN_p25_cdc**, applied in one transaction like the others; the number is taken at the merge from the allocation table (section 2.3 of the integration plan: "next free, expected after phase 24's"). Names are prefixed `cdc_`; they do not touch `live_*` (phase 24) or `data_transfer`.

```sql
-- the other database, as an administrator described it; no secret is in this row
CREATE TABLE kingres_cp.cdc_source (
    source_id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name           text   NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    kind           text   NOT NULL CHECK (kind IN ('postgres', 'mysql', 'mariadb', 'sqlserver', 'oracle', 'db2')),
    host           text   NOT NULL,
    port           int    NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database_name  text   NOT NULL,          -- the database, or for Oracle the service name or SID; for SQL Server one database
    container_name text,                     -- Oracle: the PDB
    instance_name  text,                     -- SQL Server: a named instance
    user_name      text   NOT NULL,
    sslmode        text   NOT NULL CHECK (sslmode IN ('verify-full', 'verify-ca')),
    ca_digest      text,
    secret_id      text,                     -- the sealed file of the shared credential store; kind 'cdc-source'
    secret_generation bigint NOT NULL DEFAULT 0,
    created_by text NOT NULL, created_by_oid bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
    last_test_at timestamptz, last_test_code text, last_test_version text, last_used_at timestamptz
);

CREATE TABLE kingres_cp.cdc_mirror (
    mirror_id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name           text   NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    source_id      bigint NOT NULL REFERENCES kingres_cp.cdc_source (source_id),
    database_name  text   NOT NULL,          -- the target database of the cluster (it exists; it is not a private database)
    state          text   NOT NULL CHECK (state IN ('draft','preflight','ready','preparing','snapshotting','streaming','degraded','paused',
                                                    'stopping','stopped','broken','failed')),
    state_detail   text,                     -- a code and a short sentence, never a text of the other server
    name_case      text   NOT NULL DEFAULT 'lower' CHECK (name_case IN ('lower', 'exact')),
    truncate_mode  text   NOT NULL DEFAULT 'apply' CHECK (truncate_mode IN ('apply', 'block')),
    on_blocked_table text NOT NULL DEFAULT 'pause' CHECK (on_blocked_table IN ('pause', 'skip')),   -- C4; 'skip' is the owner's choice (P25-11)
    snapshot_mode  text   NOT NULL DEFAULT 'auto' CHECK (snapshot_mode IN ('auto', 'initial', 'incremental')),
    options        jsonb  NOT NULL,          -- the request: the acknowledgements (closed list of codes), limits; no secret
    preflight      jsonb,                    -- the report of section 9, with the digest of its input
    progress       jsonb,                    -- a summary for lists; the truth is in the progress row of the target and in the keeper
    source_identity text,                    -- the sourceId of the CCE Hello at the first start (C3, section 4)
    driver_digest  text,                     -- section 12
    mapping_version int   NOT NULL DEFAULT 1,-- the version of the type mapping the mirror started with (section 23)
    term           bigint NOT NULL DEFAULT 0,-- raised by a new leader before it starts an applier (C3)
    restore_epoch  bigint NOT NULL DEFAULT 0,
    record_position jsonb,                   -- the last position that the keeper saw committed, written at each pass: the check against a restored target (section 22)
    record_seq     bigint NOT NULL DEFAULT 0,-- the commit_seq of the progress row at that time
    created_by text NOT NULL, created_by_oid bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(), started_at timestamptz, stopped_at timestamptz
);

CREATE TABLE kingres_cp.cdc_mirror_table (
    mirror_id      bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    source_schema  text   NOT NULL,
    source_table   text   NOT NULL,
    target_schema  text   NOT NULL,
    target_table   text   NOT NULL,
    kind           text   NOT NULL CHECK (kind IN ('local', 'reference', 'distributed', 'schema')),
    distribution   jsonb,
    state          text   NOT NULL CHECK (state IN ('pending','snapshotting','mirrored','blocked','failed','excluded','released')),
    snapshot_method text  CHECK (snapshot_method IN ('initial', 'incremental')),
    columns        jsonb  NOT NULL,          -- the descriptor list C8 compares (section 4)
    structure_digest text NOT NULL,
    insert_only    boolean NOT NULL DEFAULT false,
    blocked_code   text,                     -- structure_changed, truncate_seen, unexpected_duplicate, row_missing, change_not_carried
    blocked_at     jsonb,                    -- the position at which it was blocked
    skipped_events bigint NOT NULL DEFAULT 0,
    rows_copied    bigint NOT NULL DEFAULT 0,
    rows_applied   bigint NOT NULL DEFAULT 0,
    snapshot_cursor jsonb,                   -- a copy for display of the last key of the last committed chunk; the only resume state is `snapshot_cursors` of the progress row (section 7)
    mirrored_at    jsonb,                    -- the position at which the table became mirrored: strict mode applies only above it (section 7)
    last_code      text,
    PRIMARY KEY (mirror_id, source_schema, source_table)
);
-- one mirror per target table of a database
CREATE UNIQUE INDEX cdc_mirror_table_target ON kingres_cp.cdc_mirror_table (target_schema, target_table, mirror_id);

-- everything a mirror creates, written before it is created (as phase 24's R13); a signal table is never here: the product creates none
CREATE TABLE kingres_cp.cdc_mirror_object (
    mirror_id bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    side      text   NOT NULL CHECK (side IN ('source', 'cluster', 'target')),
    kind      text   NOT NULL CHECK (kind IN ('publication', 'slot', 'role', 'schema', 'table', 'trigger', 'function', 'grant', 'progress_row', 'comment')),
    name      text   NOT NULL,
    state     text   NOT NULL CHECK (state IN ('planned', 'created', 'dropped', 'left')),
    updated_at timestamptz NOT NULL DEFAULT now(),
    object_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY
);

-- the journal of what a person should see: bounded in count and in age
CREATE TABLE kingres_cp.cdc_mirror_event (
    event_id  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mirror_id bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    at        timestamptz NOT NULL DEFAULT now(),
    code      text   NOT NULL,               -- structure_changed, truncate_applied, position_lost, driver_changed, ...
    table_ref text,
    detail    jsonb                          -- bounded; a DDL text is cut at 8 KiB and shown escaped, never run
);

-- an administrator's acknowledgement of a changed driver (section 12)
CREATE TABLE kingres_cp.cdc_driver_ack (
    mirror_id bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    server_id text   NOT NULL,
    kind      text   NOT NULL,
    digest    text   NOT NULL,
    ack_by    text   NOT NULL, ack_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (mirror_id, server_id, kind, digest)
);
```

**In each target database** (made by the task `cdc.prepare`, owned by the service role, in a schema that only the service role may change): the schema `kingres_mirror`; the table `kingres_mirror.progress (mirror_id, term, commit_seq, position jsonb, "order" bytea, restore_epoch, snapshot_cursors jsonb, updated_at)` (`position` holds a full copy or, for a large position, a delta since the last full copy, section 4), a local table on the map group's primary (phase 24's choice, E9); the function `kingres_mirror.guard()`; the roles `kingres_mirror_<id>` and `kingres_mirror_apply_<id>` (cluster-wide objects, made on every node with the router's role call as the other roles are).
**The migration adds no exclusion trigger for the tasks of this feature** (C14): its rows in the one exclusion matrix are the refusals of other operations by a mirror **record**, in section 22 (codes `KX-P25-A` and `KX-P25-B`, placeholders). It adds the checks of the closed enums of section 21 and one table-free change: nothing in `cluster_setting`, whose `cdc` document is created at the first write. A mirror that ends keeps its rows for `cdc.retentionDays`; the keeper then deletes them.

## 15. Settings

The cluster settings, in the block `cdc` of `GET` and `PATCH /settings/cluster` (additive, like `liveTransfer`), read from the system database **at the moment of use** (C1). **None needs a restart and none changes a running instance.** A value outside the range is 422 with the field. The host settings (the runner's heap and options) are a file of the package, read at the **next start of a runner**, never a restart of anything running.

| Name | Type | Range | Default | Level | A change applies |
|---|---|---|---|---|---|
| `cdc.enabled` | bool | | `false` | cluster | at the next decision; cannot go off while a mirror is active; **cannot go on until every server reports the capability** (section 23) and, while a stored secret is needed, every server reports `sealed` (phase 24's R4) |
| `cdc.paused` | bool | | `false` | cluster | at the next transaction boundary of every applier |
| `cdc.maxMirrors` | int | 1 to 16 | 4 | cluster | at the next start of a mirror |
| `cdc.giveWay` | bool | | `true` | cluster | at the next transaction (C14) |
| `cdc.applyGroupTx` | int | 1 to 1000 | 100 | cluster | at the next cluster transaction |
| `cdc.applyBatchRows` | int | 1 to 10000 | 500 | cluster | at the next transaction |
| `cdc.applyMaxTps` | int | 0 (no limit) to 100000 | 0 | cluster, per mirror | at the next transaction |
| `cdc.heartbeatSeconds` | int | 10 to 3600 | 60 | cluster | at the next start of a runner; the native reader at the next pass |
| `cdc.frameMaxBytes` | int64 | 1 MiB to 64 MiB | 8 MiB | cluster | at the next start of a runner |
| `cdc.inflightBytes` | int64 | 4 MiB to 1 GiB | 32 MiB | cluster | at the next start of a runner |
| `cdc.maxTransactionBytes` | int64 | 64 MiB to 64 GiB | 8 GiB | cluster | at the next transaction |
| `cdc.pauseDisconnectMinutes` | int | 1 to 1440 | 10 | cluster | at the next keeper pass |
| `cdc.runnerMaxRestarts` | int | 1 to 100 | 10 | cluster | at the next restart of a runner (per hour) |
| `cdc.snapshot.incrementalMinBytes` | int64 | 1 GiB to 10 TiB | 10 GiB | cluster, per mirror | at the next snapshot decision |
| `cdc.snapshot.chunkRows` | int | 100 to 1,000,000 | 10,000 | cluster, per mirror | at the next chunk |
| `cdc.snapshot.maxMBps` | int | 0 (no limit) to 10000 | 100 | cluster, per mirror | at the next chunk |
| `cdc.snapshot.workers` | int | 1 to 8 | 2 | cluster, per mirror | at the next table (the tables copied at once; the connector's `snapshot.max.threads`) |
| `cdc.retentionPassSeconds` | int | 30 to 3600 | 300 | cluster | at the next pass |
| `cdc.retentionMinSeconds` | int | 3600 to 2,592,000 | 86,400 | cluster | at the next preflight |
| `cdc.structurePollSeconds` | int | 10 to 3600 | 60 | cluster | at the next pass |
| `cdc.guardAuditSeconds` | int | 10 to 3600 | 60 | cluster | at the next pass |
| `cdc.guardRepair` | bool | | `false` | cluster | at the next audit: whether the keeper re-makes a missing guard by itself |
| `cdc.requireNoOtherSuperusers` | bool | | `false` | cluster | at the next preflight (section 6) |
| `cdc.drift.mode` | text | `off`, `sample` | `off` | cluster, per mirror | at the next pass |
| `cdc.positionFullEvery` | int | 10 to 100000 | 1000 | cluster | at the next commit: a full copy of a large position (a GTID set) every so many commits, a delta between |
| `cdc.drift.intervalMinutes`, `cdc.drift.rangeRows` | int | 10 to 10080; 100 to 1,000,000 | 1440; 10,000 | cluster | at the next pass |
| `cdc.maxRetainedWalBytes` | int64 | 1 GiB to 1 TiB | 20 GiB | cluster, per mirror | at the next pass (a PostgreSQL source's slot, R8 of phase 24 applied to the source) |
| `cdc.lagWarnSeconds` | int | 10 to 86400 | 300 | cluster | at the next pass |
| `cdc.connectTimeoutSeconds` | int | 2 to 120 | 10 | cluster | at the next connection |
| `cdc.retentionDays` | int | 1 to 365 | 30 | cluster | at the next pass |
| `cdc.runnerHeapMB` (host file) | int | 128 to 16384 | 512 | server | at the next start of a runner on that server |

`cdc.enabled` is **independent** of `liveTransfer.enabled` and of `dataTransfer.enabled`; the code that is shared (the applier core, the native adapter, the connection test) is a library, so switching one on never switches another on, and with `liveTransfer.enabled` off the keeper of this feature does its own slot reading.

## 16. REST contract draft

Additive, revision **0.x.0 (taken at merge)**; a new tag `Cdc`; every operation follows the conventions of `openapi.yaml` (`x-required-role`, the closed problem codes, 202 with a task for work that takes more than a request). Every operation of the tag answers 403 `cdc_disabled` while the switch is off (C1), except the cluster settings.

| Operation | Method and path | Role | Result |
|---|---|---|---|
| `listCdcSources`, `getCdcSource` | `GET /cdc/sources`, `GET /cdc/sources/{sourceId}` | `kingres_ops` | the sources, no secret; `hasPassword` |
| `createCdcSource`, `updateCdcSource`, `deleteCdcSource` | `POST /cdc/sources`, `PUT`, `DELETE /cdc/sources/{sourceId}` | `kingres_admin` | 201; write-only `password`, `clientKey`, `clientCertificate`, `rootCertificate`; 422 `credential_seal_unavailable`, 422 `address_refused`; a `PUT` that changes the kind, host, port, user, database, container or instance without a new secret is 422 `secret_rebind_required` (C12); a delete is 409 `source_in_use` while a mirror uses it |
| `testCdcSource` | `POST /cdc/sources/{sourceId}/test` | `kingres_admin` | 200 with the checks (reachable, TLS, version, privileges, settings, driver, runner on every server), never a text of the other server |
| `listCdcMirrors`, `getCdcMirror` | `GET /cdc/mirrors`, `GET /cdc/mirrors/{mirrorId}` | `kingres_ops` | the records with state, lag, position (a display form), per-table summary |
| `createCdcMirror` | `POST /cdc/mirrors` | `kingres_admin` | 201 `draft`; the source, the target database, the tables and their targets, `nameCase`, `truncate`, `onBlockedTable`, `snapshotMode`, the acknowledgements |
| `deleteCdcMirror` | `DELETE /cdc/mirrors/{mirrorId}` | `kingres_admin` | 202 with the task `cdc.abandon`; only for a mirror in `draft`, `ready` or `failed` (409 `mirror_active` otherwise); a stopped mirror's record is removed by the keeper after `cdc.retentionDays` |
| `updateCdcMirror` | `PUT /cdc/mirrors/{mirrorId}` | `kingres_admin` | while `draft`, `ready` or `paused` only (409 `mirror_active`) |
| `preflightCdcMirror` | `POST /cdc/mirrors/{mirrorId}/preflight` | `kingres_admin` | 202 with a task; the report of section 9 with blockers, acknowledgements, notes, the statements for the source's administrator (never run by the product), the estimates |
| `startCdcMirror` | `POST /cdc/mirrors/{mirrorId}/start` | `kingres_admin` | 202 with a task; body: the digest of the preflight and the acknowledgement codes; 409 `preflight_stale`, 422 `ack_required` naming the item, 422 `package_missing` and `driver_missing` naming the server |
| `pauseCdcMirror`, `resumeCdcMirror` | `POST .../pause`, `.../resume` | `kingres_admin` | 200 |
| `stopCdcMirror` | `POST .../stop` | `kingres_admin` | 202; body: `tables` (`keep` or `drop`) and the confirmation text |
| `resnapshotCdcMirror` | `POST .../resnapshot` | `kingres_admin` | 202; body: the tables (all if empty), the confirmation text, `acknowledge: table_unavailable:<t>` |
| `listCdcMirrorTables`, `retryCdcTable`, `excludeCdcTable` | `GET .../tables`, `POST .../tables/{schema}/{table}/retry`, `.../exclude` | `kingres_ops`, `kingres_admin`, `kingres_admin` | per-table state, code, skipped events, snapshot progress; `retry` answers 409 `resnapshot_required` for a table that skipped events (section 6) |
| `listCdcMirrorEvents` | `GET .../events` | `kingres_ops` | the journal, paged |
| `repairCdcMirrorGuard` | `POST .../guard/repair` | `kingres_admin` | 202; remakes a missing guard (the statements of section 6), after the confirmation |
| `resumeCdcMirrorAfterRestore` | `POST .../resume-after-restore` | `kingres_admin` | 202 with the task `cdc.resumeAfterRestore`; **kinds with a log that holds the position only** (not PostgreSQL): checks that the source still has the restored position and continues from it; 409 `restore_unsafe` for PostgreSQL |
| `releaseCdcMirrorTables` | `POST /cdc/release` | `kingres_admin` | 202; body: the database and the tables; for an orphan guard only (section 6) |
| `listCdcServers` | `GET /cdc/servers` | `kingres_ops` | per server: package version, JRE, the drivers with digest and version, the socket, the runners, the free memory |
| `confirmCdcDriver` | `POST /cdc/mirrors/{mirrorId}/drivers/confirm` | `kingres_admin` | records the acknowledgement of a changed driver |

Problem codes added to the closed list: `secret_rebind_required`, `resnapshot_required`, `durability_async`, `runner_memory_unavailable`, `cdc_disabled`, `mirror_active`, `source_in_use`, `preflight_stale`, `ack_required`, `package_missing`, `driver_missing`, `driver_changed`, `runner_unavailable`, `runner_incompatible`, `source_not_ready`, `source_version_unsupported`, `type_refused`, `tables_without_key`, `name_collision`, `snapshot_too_long`, `position_lost`, `restore_unsafe`, `not_available_in_container`, `address_refused`, `credential_seal_unavailable`, and the blocker codes of sections 4, 7, 9 and 10 and of rules C7 and C19 (for example `encoding_not_utf8`, `conversion_selftest_failed`, `lob_columns_present`) as `blockers[].code` (not as problem codes). The cluster settings `cdc` block is the document of section 15.

## 17. Internal API

Additive, on the mutual-TLS server-to-server API (`internal/internalapi`); the internal protocol version stays 1 unless phase 19's rule on a bump applies. The **stream does not use it** (section 8).

| Call | Purpose |
|---|---|
| `POST /host/cdc` | This server's report: package and runner protocol version, the JRE found, the manifest of the drivers (file, size, digest, version), the state of the socket unit, the runners running here, free memory and file descriptors. Read by the leader for `listCdcServers`, for the preflight and for the alerts; **no secret** |
| the credential store's calls | The sealed slot of a source's secret travels as phase 24's connection secrets do (F4): the leader reads it when it starts a mirror and sends it to its own runner over the local socket, never to another server in clear |

A server that does not know the call answers 404 and counts as "no package"; the setter of `cdc.enabled` and the start of a mirror refuse until every server reports (section 23).

## 18. Tasks and the keeper

### The shape: short tasks around a long stream (as phase 24's, section 10)

A mirror lasts months, so it is a **record with a state** and two kinds of work: **tasks**, short, each a list of steps with a clear end, and **the keeper**, a job of the manager leader (`scheduler.Add`, every 5 s with jitter, F5) that is not a task. The keeper reads the records, starts and stops the goroutines the service owns while it leads (the applier, the **observer** of each source, the supervisor of each runner), reads the slots and the lag, applies the PostgreSQL caps (R8 of phase 24), polls the structure and the retention, audits the guard, writes the summary and raises and clears the alerts. **A pass never calls a source**: every read of a source (the retention, the structure, the position, the slot) is made by the observer of that source (its own goroutine, with a hard deadline of `cdc.connectTimeoutSeconds` x 3, a statement timeout and a TCP user timeout), which publishes its last result with its time; a source that does not answer stops only its own observer and shows as a stale result, and the caps and checks of every other mirror run in the same pass. A pass returns `ErrDeposed` when its term is over; the goroutines stop with their context.
**Every pass and every resume checks the restore epoch and the record position against the progress row** (section 22).

### The task kinds

All have the subject `cdc/<mirror id>` (so one unfinished task per mirror, and it is not the subject of a failover, a rebalance or a server operation), carry `database` and `mirrorId` in the input (so that phases 22 and 23 and the matrix can read them), re-read the switch, the record and the role at every step, and are idempotent except where marked. A task that creates objects first writes them to `cdc_mirror_object` as `planned`.

| Kind | Steps | Cancel, pause | A change of leader | What a failure leaves | Exclusion triggers |
|---|---|---|---|---|---|
| `cdc.preflight` | 1 read the record and the source; 2 connect through the egress rule, probe (section 9), read the packages on every server; 3 read the catalog of the source, build the mapping and the name plan; 4 run the canary through a short-lived runner (a JVM kind); 5 store the report with the digest of its input | cancellable; read only | runs again from step 1 | the state back to `draft` with the code | none (read only) |
| `cdc.prepare` | 1 re-check the digest; 2 PostgreSQL: plan and create the **publication and slot** on the source (phase 24's R2, with the logical-message prefix known to the reader), record the consistent point; 3 create the roles; 4 create the schema, the tables (generator or phase 24's shape grammar), the distribution **by the existing task `table.distribute`** per table while empty, waited for paused without a lock while a failover makes it refuse; 5 the grants, the triggers and the function (section 6); 6 the progress row; 7 state `snapshotting` | cancellable until step 7; the slot step `NonIdempotent` with a `Recover` | runs again; each step checks what exists | `OnFail` removes what the objects list says (reverse order) and leaves the tables only if the administrator chose it | **none** (C14): it uses the existing `table.distribute`, whose exclusions the owner accepted |
| `cdc.snapshot.table` | 1 block the table; 2 truncate it through the router (with the acknowledgement of the request); 3 set it `snapshotting` and record the snapshot id; 4 hand the table to the keeper, which asks the runner or the native reader for the snapshot | cancellable until step 3 | runs again | the table stays `blocked` | none |
| `cdc.stop` | 1 state `stopping`, the keeper stops the applier and the runner; 2 PostgreSQL: drop the slot and publication (checking that no walsender uses the slot); 3 `tables: keep`: remove the guard and give the tables to the requesting role, drop the progress row and the roles, remove the marker; `tables: drop`: drop the tables; 4 state `stopped` | not cancellable after step 2 | runs again | paused with the objects `left` listed; the janitor of the keeper repeats | none; it gives way to everything |
| `cdc.guard.repair` | 1 compare the catalog with the expected guard; 2 remake what is missing (section 6); 3 record the repair | cancellable | runs again | the alert stays | none |
| `cdc.resumeAfterRestore` | 1 check that the mirror is `broken` with `restore_epoch_changed` or `progress_behind_record` and that the kind is not PostgreSQL; 2 through the observer, check that the source still has the restored position (the headroom of section 11) and that its head is not below it (C3); 3 record the new restore epoch and record position, set the mirror `paused`; the administrator resumes it | cancellable | runs again | the mirror stays `broken` with the code of the check that failed | none |
| `cdc.release` | the orphan guard of a database: remove it for the listed tables (section 6) | cancellable | runs again | the tables stay guarded | none |
| `cdc.abandon` | a draft, ready or failed mirror (`deleteCdcMirror`): remove every recorded object on the three sides | not cancellable | runs again | never fails the record; objects `left` are listed and retried | none |

**The keeper's pass by state.** `snapshotting`: start the runner or the native reader, ask for the snapshots in order within `cdc.snapshot.workers`, read the progress, move a table to `mirrored` when its snapshot completed and the committed position has passed its mark (section 7, `mirrored_at`); `streaming`, `degraded`: keep the applier and the supervisor running, read the lag, poll the structure and the retention, audit the guard, compare the restore epoch and the record; `paused`: stop the applier, disconnect the runner after the delay, keep the PostgreSQL caps; `broken`: do nothing but the PostgreSQL caps, the observer and the audit; `stopped`: the janitor.
**A mirror's tasks are in no failover exclusion** (C14); **a failover starts at once during any of them** (a test of section 25).

## 19. Console

A page **Mirrors** (a new entry beside Transfers when phase 24 is built), role-gated (`kingres_ops` reads, `kingres_admin` acts), with three states of its own:

- **Off.** `cdc.enabled` is off: one panel that says what a mirror is, what turning it on installs and starts (nothing but the switch: no job, no connection), what it needs (the optional package on every server, a source set up as section 9 says) and a button for `kingres_admin`. The switch refuses with the reason when a server lacks the capability or the sealed store.
- **Empty.** No mirror: the button of the guided set-up and the list of the six kinds with their supported versions.
- **Error.** An unreadable switch ("cannot read the setting; nothing was started"); a lost leader (the last record with its age); `package_missing` or `runner_incompatible` for a server (the server named, with the install step); a cluster formed by the Kubernetes chart ("not available on a cluster formed by the chart or operator", the reason, no button).

**The guided set-up** (a page of steps, each saved as a draft): (1) the source: the kind, the address, the account, the TLS pin; the secret is typed once and shown never; **test** with the checks listed by kind. (2) The **preflight report** as a table of blockers (with the statements for the source's administrator, to copy; the product runs none of them), acknowledgements (each a checkbox with the plain sentence and an example of the value that changes), and notes; the headroom of the source's log; what the snapshot does to the source; what the product would write to the source (nothing, or the named item). (3) The tables and their targets: kind of each (the set-up proposes as phase 24's), the names the target will have, the columns and types with the mapping outcome of each column. (4) The snapshot (auto, initial, incremental), the limits, the truncate choice. (5) The review: the cost statement in plain words (a JVM on every server for the four kinds, the read-only guard and what it does not bind, the source's retention is the clock, a table that changes structure stops) and the start.
**A mirror's page**: the state and the reason; the lag (seconds and, where known, bytes); the position in its display form; the retention headroom; one row per table (state, rows, lag, code, skipped events) with `retry`, `exclude`, `re-snapshot`; the journal; the runner's state per server; the guard's state; the buttons **pause**, **resume**, **stop** (a confirmation text and the choice keep or drop), **re-snapshot** (the confirmation and the sentence "this table will be empty and then partial for readers"), **repair guard**, **release**. A blocked table shows the old and the new column list; a lost position shows the one next action, the re-snapshot with its estimate.
**Accessibility and the tests of the console** follow the rules of `dev/documentation.md` and the existing tests of the pages (states off, empty, error, and the confirmations).

## 20. kingres-cli

A group `cdc`: `cdc source create|list|get|update|delete|test`, `cdc mirror create|list|get|update|preflight|start|pause|resume|stop|resnapshot|delete` (`stop --all` stops every active mirror and keeps the tables, after one confirmation, by one `stopCdcMirror` per mirror: the emergency path of rule C1), `cdc table list|retry|exclude`, `cdc events`, `cdc guard repair`, `cdc resume-after-restore`, `cdc release`, `cdc servers`, `cdc driver confirm`, `cdc settings get|set`. Secrets are read from a file descriptor or the terminal without echo, as the other commands do, never from an argument; the output of a preflight is a table and, with `--json`, the report; every command has a test in the CLI table test and a page in the documentation, and the contract table of the CLI is generated from `openapi.yaml` as for the others. (Phase 20's packaging of the CLI is unchanged.)

## 21. Alerts, metrics, audit, roles

**Alerts** (new `AlertKind` members of the closed enum; one open alert per kind and subject; raised and cleared by the leader's monitor):

| Kind | Subject | Level | Raised when |
|---|---|---|---|
| `cdcBehind` | mirror | warning, critical at ten times | the lag is above `cdc.lagWarnSeconds` |
| `cdcRetentionRisk` | mirror | warning at 50 percent of the retention, critical at 20 percent headroom | section 11 |
| `cdcRetentionLost` | mirror | critical | `position_lost` |
| `cdcBroken` | mirror | critical | state `broken` (the code is in the alert) |
| `cdcStructureChanged` | mirror and table | warning | C8 |
| `cdcTableBlocked` | mirror and table | warning | a table `blocked` for any code of section 6 |
| `mirrorGuardBroken` | mirror and table | critical | the audit of C6 |
| `mirrorDiverged` | mirror and table | critical | the drift check |
| `cdcRunnerFailing` | mirror | warning, then the mirror is `paused` | `cdc.runnerMaxRestarts` reached |
| `cdcPackageMissing` | server | warning | a server cannot run the runner while the feature is on |
| `cdcDriverMissing`, `cdcDriverDiffers` | server and kind | warning | section 12 |
| `cdcSlotBehind` | mirror | warning at 50 percent of `cdc.maxRetainedWalBytes`, critical at 100 | a PostgreSQL source's slot |
| `cdcSourceLag` | mirror | warning | the source's own capture is behind (SQL Server and DB2) |
| `cdcSecretUnsealed` | server | warning | phase 24's R4 for this feature |
| `cdcConnectionHint` | mirror | info | a server was added, so the source's firewall may need its address (section 22) |

**Metrics** (Prometheus text of `kingresd`, registered when the service starts, so absent while off, C1): `kingres_cdc_mirrors{state}`, `kingres_cdc_lag_seconds{mirror}` (the age of the last applied transaction's source commit time: the source's clock; skew is the writer's note), `kingres_cdc_lag_bytes{mirror}` (PostgreSQL only), `kingres_cdc_applied_transactions_total`, `kingres_cdc_applied_events_total{op}`, `kingres_cdc_skipped_events_total{table}` (blocked tables), `kingres_cdc_snapshot_rows_total`, `kingres_cdc_snapshot_progress{mirror,table}`, `kingres_cdc_runner_restarts_total`, `kingres_cdc_runner_rss_bytes`, `kingres_cdc_retention_headroom_seconds{mirror}`, `kingres_cdc_source_lag_seconds{mirror}`, `kingres_cdc_errors_total{code}`. Labels are numeric ids, never a host or a table name.

**Audit** (new actions of the closed enum, each with the mirror id and the codes, never a secret or a value): `createCdcSource`, `updateCdcSource`, `deleteCdcSource`, `testCdcSource`, `createCdcMirror`, `updateCdcMirror`, `deleteCdcMirror`, `preflightCdcMirror`, `startCdcMirror`, `pauseCdcMirror`, `resumeCdcMirror`, `stopCdcMirror`, `resnapshotCdcMirror`, `retryCdcTable`, `excludeCdcTable`, `repairCdcMirrorGuard`, `resumeCdcMirrorAfterRestore`, `releaseCdcMirrorTables`, `confirmCdcDriver`, `updateCdcSettings`, and the system events of the keeper (`cdc.broken`, `cdc.positionLost`, `cdc.tableBlocked`, `cdc.truncateApplied`, `cdc.guardBroken`).

**Roles.** `kingres_admin`: sources, mirrors, every action and the settings; `kingres_ops`: list and read (no secrets); `kingres_readonly`: nothing of the tag. No fifth role. The PostgreSQL privileges of the **requesting role** decide what it may create in the target (it needs `CREATE` on the target schema and `CREATEROLE` is **not** needed: the service role makes the roles).

## 22. Cluster operations and the exclusion matrix

A mirror **writes through the router as an ordinary writer** and reads from outside the cluster, so most cluster operations meet it as they meet any application. The table says, per operation, exactly what happens.

| Operation | What happens to a mirror |
|---|---|
| **Failover of a shard group** | Not excluded either way (C14). The applier's statement that meets it fails with `KS001` or a connection error and the cluster transaction is repeated; the progress row makes it exactly once (C3), **provided the target database has durability `sync` or `syncApply` (C19)**. The mirror's tasks are in no failover exclusion and a failover requested during any of them starts at once |
| **Failover of the map group, a leader change, a restart of `kingresd`** | The keeper of the new leader resumes from the record: it raises the term in a committed transaction, starts the applier and **starts the runner on its own server** from the committed position. The source sees a **new client address**, so its firewall must admit every server of the cluster (the console lists them, as phase 24 does). The runner of the old leader ends when its connection closes or after 60 s without a frame; if both ran for a moment, the fence stops the older applier at its next transaction (C3) and the source's replica id would collide, which the old runner's end resolves |
| **Bucket move, split, rebalance (manual or automatic), schema move, drain, removal of a server** | **Not excluded.** Exactly: the mirror's statements are routed; while a bucket is being switched the router fails a write to it with the retryable `KS001` and the applier repeats the whole cluster transaction (its progress row rolled back with it), so nothing is lost or doubled; the applier's `giveWay` stops it from taking **new** source transactions while a rebalance, a drain, a failover or an upgrade runs, and the stream keeps filling the bounded queue, then the runner's window, then the connector stops reading: the source is not hurt, but **its log's retention is the clock** (section 11) and the PostgreSQL slot is under its caps. The rows of a mirrored table move by logical replication in the **replica** role (phase 24's K7), so the guard trigger (kind `O`) does not fire for the cluster's own movement and the guard's privileges do not apply to its superuser sessions: **[Needs verification]** X11 on 18 and 19 shows that moves, splits and rebalances of a guarded table keep the rows, the owner, the grants and the trigger |
| **Table operations** (`create_distributed_table`, `alter`, `undistribute`, the online variants, partition operations) on a mirrored table | **Refused** (409 `mirror_active`, `KX-P25-B`): they make a new table (K10), which would lose the owner, the grants and the trigger **[Needs verification]** X11, and they change what the descriptor describes. The administrator stops the mirror with `tables: keep`, operates, and starts a new mirror, or releases the table |
| **Server add** | Allowed. The new server must have the package before the leader can move to it (`cdcPackageMissing`), and the source's firewall must admit its address (the hint alert `cdcConnectionHint`, info) |
| **Upgrade (phase 19) and a restart of any server** | Section 13: the mirror is interrupted for seconds and resumes; it never blocks an upgrade; a mixed state waits on the protocol check; phase 19 is asked to name an active mirror as a warning and to allow `cdc.stop` and `cdc.abandon` during the state `mixed` |
| **Restore (phase 22): cluster, instance, database, table** | **Refused while a mirror is active** (`KX-P25-A`), as for a transfer (F12: phase 22 refuses unless `endTransfers`; this design asks it to list mirrors in the same way, `endMirrors`, which sets each mirror `broken` in the journal first). **The restore epoch and the record position are the net that does not depend on that being remembered**: the keeper compares at every pass and resume (a) the `restoreEpoch` with the one recorded in the mirror, and (b) the progress row's `commit_seq` and position with `cdc_mirror.record_seq` and `record_position` that the keeper wrote at its last pass; a difference sets the mirror `broken` with `restore_epoch_changed` or `progress_behind_record`, drops nothing and never resumes by itself. **What an administrator may then do**: for **PostgreSQL** the restored progress row is behind the slot's `confirmed_flush_lsn` (phase 24's R9), so the changes between are gone from the source's slot and the only way is a **re-snapshot**; for the **other kinds** nothing at the source moved when the target was restored, so `resumeCdcMirrorAfterRestore` checks that the source still has the restored position (the retention headroom of section 11) and **continues from it**, applying again what the restore had removed (the fence skips nothing it should not, because the row and the data were restored together). A restore of the system database alone (the mirror's record older than the target) is the second comparison |
| **Clone, snapshot, revert, reopen, drop, update of the database (phase 23) and table snapshots of a mirrored table** | **Refused while a mirror of the database is active** (409 `mirror_active`, `KX-P25-A`; the closure ends the applier's sessions, and a copy or a revert of the target would give the progress row and the data an old state or an orphan guard). **This design relies on phase 23's refusal on its side**, by the input field `database` of every task of this feature. A clone of a database whose mirror was stopped with `tables: keep` is an ordinary database; a database whose guard remained after a restore or a deleted record is an **orphan** that the administrator releases (section 6) |
| **Warm-up (phase 20)** | Mirrored tables may be warm tables; the applier's writes keep them warm and need no exception; every `cdc.*` kind is in "known not to matter" for the warm-up's `giveWayKinds` (the applier is write load that warm-up does not wait for) |
| **`wal.move`, `config.restart`, `cluster.upgrade`, `server.*`** | Instance stops are failovers of the groups they touch (first row); nothing here adds an exclusion |
| **A transfer (phase 24)** | A database that is the target of a mirror cannot be the **private** database of an incoming transfer (the private names do not match a mirror's, and nobody connects to a private database); a table cannot be in both; the switches and the settings are separate |
| **Kubernetes (phase 21)** | **Not available in the first release**: `startCdcMirror` and the source's test answer 422 `not_available_in_container` under `orchestrator: kubernetes`, and the console shows no button that cannot succeed, for the reason phase 24 gives (the source's firewall must admit every server of the cluster, and pod addresses change at every recreation), and for one more: the runner is started by socket activation of a host's init system, which a pod does not have. **What a later increment needs**: an egress address of the cluster that survives a pod's recreation (a NAT or an egress gateway), the runner as a **sidecar container** of the pod sharing the socket by a volume and started by the pod's own lifecycle, the image variant `-cdc`, and the operator's pod template; the guide names this and nothing is built for it now. **This design relies on phase 21** for the name of the setting that says a cluster was formed by the chart |
| **Ledger tables, columnar tables, time-partitioned tables** | Not mirror targets (refused at the preflight: a ledger table is carried only as data by a transfer's end, ADR 0028; a columnar table has no `UPDATE` or `DELETE`; the policy of `kingres_timepart` is the cluster's own) |

### Rows for the shared exclusion matrix

This phase does not replace a shared trigger function, and its tasks are in no failover exclusion (C14). It adds to the one shared matrix (section 4 of the integration plan) **rows in which a mirror record (not a task) in a state that is not terminal refuses another operation**, read under the same system-database lock (`kingres_cp.lock_operations()`) that the other exclusions take, in a function and a trigger **of its own** (the rule that phases 20, 22 and 23 follow). Codes are placeholders, taken at the merge from the next free in the block.

| Row | Mode | What |
|---|---|---|
| `cdc.*` against `server.failover`, `replication.restorePreferredPrimaries` | **no exclusion either way** | C14; a task that waits for `table.distribute` pauses without a lock while it is refused |
| a mirror record of database D (state not `draft`, `ready`, `failed` or `stopped`: an active mirror, C1) against `database.drop`, `database.update`, `database.clone`, `database.snapshot.*`, `table.snapshot.*` of its tables, `database.reopen`, `backup.restore.database`, `backup.restore.table` into D | refused, `KX-P25-A`, 409 `mirror_active` | the closure of phase 23 and the loads of phase 22 end sessions of D and change what the progress row describes; **this design relies on phases 22 and 23 to list these kinds on their side** |
| a mirror record of database D against `table.distribute`, `table.alter`, `table.undistribute` and the online variants on a **mirrored** table | refused, `KX-P25-B`, 409 `mirror_active` | the guard is not carried across a new table (X11) |
| a mirror record (any database, state not terminal) against `backup.restore.cluster`, `backup.restore.instance` | refused, `KX-P25-A`, unless the restore carries `endMirrors: true` (asked of phase 22) | a restore replaces the data under the progress row; the epoch and the record position are the second line |
| `cdc.stop`, `cdc.abandon` against the state `mixed` of phase 19 | allowed by phase 19's allow-list (**asked of phase 19**); every other `cdc.*` kind refused while the state stands | the keeper goes on: a mirror streams, or waits on the protocol check |
| every `cdc.*` kind against phase 20's `giveWayKinds` | "known not to matter" | the applier is write load |

The test of this phase iterates this table, as the tests of the others iterate the matrix.

## 23. Upgrade and compatibility

- **From the previous release.** The migration is additive (new tables, one check of an enum); the contract is additive; no extension changes; the new alert kinds, task kinds and audit actions are appended to the closed enums. A cluster that never switches `cdc.enabled` on is unchanged.
- **Mixed versions.** The keeper runs only on a leader that has the migration; `cdc.enabled` cannot be switched on and a mirror cannot be started until **every server reports the capability** (`POST /host/cdc` answers; the capability flag lists the CCE and protocol versions); a server of an older version answers 404 and counts as "no capability". The runner protocol and the CCE carry their version in `Hello`, and **a higher version never talks to a lower one**: the pair is refused with `runner_incompatible`.
- **A change of the CCE or of the runner's protocol** is a new version number with the old one still accepted for one release, so that a rolling upgrade can have a runner and a `kingresd` of two releases at once.
- **A change of the mapping table** (section 10) that would change what is written for an existing mirror is **not applied to a running mirror**: a mirror records the mapping version it started with, and a newer mapping is used by new mirrors and by a re-snapshot only.
- **PostgreSQL 18 and 19.** The guard, the roles, the progress row and every statement of the applier use objects that both majors have; the native reader is phase 24's (its differences, section 19 there). Nothing is read from a source's `server_version_num` except to choose the supported range.
- **The Debezium line.** A new pinned line is a change of the runner's lock file, tested with the trials of section 25 against every kind's supported versions, and shipped in a KingresDB release; a mirror survives it because the position is the applier's and the history is a rebuildable cache (section 8). Whether a serious fix of the pinned line gets a patch release of its own is question P25-14.

## 24. Failure modes

Every failure leaves the cluster as it was, or says exactly what it left. "Loud" means a state, a code, an alert and a line in the journal.

| Failure | What happens | What is left, and who acts |
|---|---|---|
| The runner process dies | The supervisor sees the closed connection, restarts it from the committed position after the backoff (section 8); the unacknowledged window is discarded and re-read | Nothing is left; after `cdc.runnerMaxRestarts` the mirror is `paused` with `runner_failing` (alert) |
| The JRE, the package or a driver is missing on the leader's server | The start is refused with `package_missing` or `driver_missing` naming the server; a running mirror whose leader moved to such a server waits `paused` with the same code | The administrator installs it; no data is touched |
| The socket unit is not there (not installed, stopped) | The connect fails with `runner_unavailable`; the mirror waits | The administrator starts the unit as root; `kingresd` cannot |
| The source is down or refuses the login | The connector fails; the keeper retries with the backoff; the mirror stays `streaming` with a stale lag and `cdcBehind`; a refused login (changed password, locked account) is `credentials_rejected` and pauses after the restarts | The administrator fixes the source or the secret (a `PUT` with the new value) |
| The source's log is gone (section 11) | `position_lost`, `broken`, nothing applied, `cdcRetentionLost` | The administrator re-snapshots (all tables, in the first version reloaded) |
| A structure change on the source | The table is `blocked` at the position, its events are skipped and counted, `cdcStructureChanged`; others go on; **a structure change that the connector cannot see** (SQL Server's capture instance, Oracle's online catalog) is found by the poll of the live structure within `cdc.structurePollSeconds`, and **the events between the change and the poll** were applied under the old descriptor, so the table is blocked and **re-snapshot is the only way back** | The administrator adjusts the table and re-snapshots it or excludes it |
| A value the mapping cannot carry (a date PostgreSQL cannot hold, a NUL, an out-of-range number) | The mirror stops at that row with the table and column named (`value_not_representable`), not `broken`: it is `paused` with the code; nothing of that transaction is applied | The administrator excludes the column or the table, or fixes the source row; the transaction is then applied |
| The applier meets a deterministic error | Three tries, then `paused` with the code (C3) | The administrator reads the code and decides |
| An anomaly (`unexpected_duplicate`, `row_missing`) on a `mirrored` table | The table is `blocked` with that code (the mirror is not trusted for it any more) | Re-snapshot the table |
| A group's primary fails over, a bucket moves | `KS001` or a connection error, the transaction repeats, exactly once | Nothing |
| The map group's primary fails over (the progress row's group) | The cluster transaction fails or is in doubt; the next fence waits for the in-doubt one (`FOR UPDATE`) and decides by the row | Nothing |
| The leader changes | The new leader resumes (section 22); the source sees a new address | If the source refuses the address: `credentials_rejected` or connect failure; the administrator admits it |
| The spool's quota is full | The receiver stops reading, the runner's window fills, the connector blocks (C16) | Nothing is lost; the source's retention is the clock |
| A PostgreSQL source's slot passes its cap | The slot is dropped by the keeper, the mirror is `broken` with `position_lost` (phase 24's R8), `cdcSlotBehind` critical | Re-snapshot |
| The runner runs out of memory | `-XX:+ExitOnOutOfMemoryError` ends it; restart as above; if it repeats the heap is too small for the transaction sizes | Raise `cdc.runnerHeapMB` for that server (a file), or lower `cdc.frameMaxBytes` |
| The target's guard was removed or changed | `mirrorGuardBroken` at the next audit; with `cdc.guardRepair` off nothing is changed | The administrator runs `repairCdcMirrorGuard` |
| A superuser wrote to a mirrored table | **Not seen by the guard if they used the applier's role**; seen by the drift check if it is on (`mirrorDiverged`) | A re-snapshot of the table |
| A truncate on the source | Applied (default) and journaled, or the table is blocked (`truncate_seen`) by choice; a source whose connector does not report truncates is **refused at the preflight** unless the request carries `truncate_not_seen` or the drift check is on (E4) | The administrator chooses the mode at the start; the guide names the connectors |
| The source's clock is wrong | Only the lag in seconds is affected (`commitTime` is the source's) | A note on the metric |
| The source fails over (a different server) | MySQL and MariaDB with GTID continue if the new server has the transactions; any other kind: `source_changed`, `broken` | The administrator decides: a re-snapshot against the new server |
| A source restored to an earlier point, or its log reset | The orders restart lower: **not** skipped as covered, because C3 stops the mirror with `order_regressed` (inside a session) or `source_regressed` (the head read at start and at every pass is below the committed position); otherwise `position_lost` or `source_changed` | Re-snapshot against the restored source |
| A transaction's `END` event counts more or fewer events than were received for the selected tables, or the connector delivers a transaction that is not whole | The mirror stops before it applies the transaction: `broken` with `txn_incomplete` (C3); nothing is applied or advanced | Re-snapshot; if it repeats, the connector's transaction metadata is not trusted for that kind (trial R3) |
| The durability of the target is `async` | Refused at the start and at every pass (`durability_async`, C19); a change to `async` under a mirror is refused | The administrator sets `sync` or `syncApply` |
| A table that skipped events is retried | 409 `resnapshot_required`: it is never resumed without a re-snapshot | Re-snapshot the table |
| `kingresd` is restarted by the package | The connections close, the runners end, the keeper resumes (section 13) | Nothing |
| A driver file changed on a server | `driver_changed` at the next start of a runner there | `confirmCdcDriver` after the administrator has checked it |
| The source's capture stops (SQL Server Agent, Db2's ASN) | No transactions arrive; `cdcSourceLag` from the capture's own monitor; the retention clock runs | The source's administrator restarts it |
| The runner's state directory is lost or full | History rebuilt in the recovery mode (section 8) or the table blocked; a full directory stops the runner with a code | The administrator frees the space |

## 25. Test plan

**Unit.** (1) CCE codec and framing: fuzz of frames, a frame over the bound, a wrong version, a transaction cut at every fragment; (2) the position kinds: `covered` and `advance` as properties against a model for every kind, with replays of every prefix, ties at an Oracle commit SCN, MySQL GTID sets with gaps and a MariaDB multi-domain stream, and a source whose orders restart lower or whose head is below the committed position (`order_regressed`, `source_regressed`) and a transaction whose `END` count differs (`txn_incomplete`); (3) the applier core against a model with a crash after every statement, a second applier, a stale term and an in-doubt commit (phase 24's tests on the CCE), and the op semantics of E3 (strict and upsert, `row_missing` for a zero or short count on `u` and `d`, the snapshot windows), and the same key in 2, 3 and 100 consecutive transactions per op (E12); (4) the mapper: every row of section 10 against golden values, every acknowledgement and refusal, the name plan; (5) the property builder: every forbidden and unknown property refused; (6) the guard statements and the audit's comparison; (7) the state machines of a mirror and of a table (an exhaustive table of edges); (8) the redactor and the secret kinds, and the binding of a secret to its tuple (`secret_rebind_required`); (9) the headroom arithmetic per kind; (10) the egress rule on the source's address.
**Runner (Java, on the developer's machine).** (11) a fake connector drives the runner through every frame, the back-pressure, the window release by `Ack`, the 60 s watchdog, a kill at every point; (12) the canary against recorded answers; (13) the classpath assembly refuses a jar outside the lists; (14) the secret filter of the logs.
**Package.** (15) as the user `kingres`: the connect to the socket works, `systemctl start` is refused, the unit runs without a capability, cannot write outside its state directory, cannot read `/var/lib/kingres`, cannot reach 127.0.0.1 or a link-local address (X10); the driver script copies, records and never loads; the package set installs and upgrades through the helper; Debian and the four RPM targets, and the image variant.
**Cluster, per source kind** (each against the kind's supported versions, both PostgreSQL majors of the target). (16) **Full flow**: define, preflight, start, initial snapshot, stream under write load, compare row by row by the canonical text at the end (C3, C5, C7). (17) **Exactly once**: kill the runner, the leader, a group primary and the map primary at random points in a random stream (C3). (18) **Incremental snapshot** of a table under writes that hit every chunk boundary (C10) and the source's statement log (X9). (19) **Retention**: pause until the log is purged; `position_lost`; re-snapshot (C11). (20) **Structure change** of every kind of change, including the ones the connector does not report (C8). A truncate on the source in each mode, and the refusal for a connector that does not report it (E4). (21) **Mapping edge values** per kind (X7). (22) **Durability**: a target with durability `async` is refused at the preflight and at the start, and `database.update` to `async` under a mirror is refused (C19). **The guard**: every role kind, every write path (C6), then a bucket move, a rebalance and a failover on a guarded table (X11). (23) **Interplay**: a rebalance, a drain, a failover and an upgrade during a stream (C14); a failover requested during each task; the exclusion matrix rows iterated. (24) **Restore**: a restore of the target and of the system database under a mirror; the epoch and the record position (section 22), `resumeAfterRestore` for a non-PostgreSQL kind and the re-snapshot for PostgreSQL. (25) **Off**: no goroutine, no connection, no process (C1). (26) The CLI and the console tests (states off, empty, error; confirmations; the guided set-up). (27) **Credentials**: the password in the process list, the environment, the state directory, the journal, the audit log and the system database: nowhere (C12).
**Trials that decide the design** (not tests of the product; each is run before the step that needs it, section 27): the list of section 28.

## 26. Measurement plan and the throughput gate

Numbers are provisional until measured; a result is written into this document and into the defaults.

**The gate SC1 (throughput).** On the three-group cluster of the developer machine, fed from a **recorded CCE stream** (so the source and the connector are out of the measurement) of 1,000,000 transactions of three row changes each (an insert, an update by key and a delete by key on tables of different shapes, half touching two groups), **with the mapper in the path**, the applier keeps up at **2,000 transactions a second** (phase 24's S1) with no more than two routed round trips of waiting per transaction; a routed `COPY` of snapshot rows reaches 50 MB a second per table with four tables in parallel. A result under half of that is treated as phase 24's S1 failure is (several applier processes, split by a hash of (table, key), each with its own progress row; the owner decides again with the numbers). **The gate is the same trial as S1 of phase 24, run on the CCE**: one result serves both.
**The runner's gate SR1.** Per connector, against a source of the kind under a write load of 1,000 transactions a second of three row changes: the connector with the runner, the socket and an applier that acknowledges at once delivers **at least 5,000 events a second**, the end-to-end lag stays under **5 seconds at the 99th percentile** with the real applier, and the runner's resident memory stays under its heap plus 256 MiB. A connector that does not reach it is not offered in that release.

| # | What | How | Use |
|---|---|---|---|
| M1 | The applier's throughput by `applyGroupTx` and `applyBatchRows`, the mapper's cost | the recorded stream, single and cross group | SC1; the defaults |
| M2 | The decode and encode cost of the JSON frames | a recorded stream at 5,000, 20,000 and 100,000 events a second | whether a binary frame is needed |
| M3 | The runner's memory and CPU by connector, transaction size and window | a source under load, a stalled applier, a 1 GiB transaction | `cdc.runnerHeapMB`, `inflightBytes`, `frameMaxBytes` |
| M4 | The cost on a source of a snapshot (locks, long transaction, undo) and of the stream | per kind under pgbench, HammerDB or the kind's own tool | the preflight's text, `cdc.snapshot.maxMBps` |
| M5 | The initial snapshot's speed per table and with several workers | tables of 10 GB of three shapes | `cdc.snapshot.workers`, the estimate |
| M6 | The headroom reads' cost and accuracy | per kind | `cdc.retentionPassSeconds` |
| M7 | The leader-change gap | from the kill of the leader to the first applied transaction of the new one, runner start included | the guide |
| M8 | The guard trigger's cost per row on a distributed table | the applier at 2,000 transactions a second with and without it | whether the trigger is kept as a second line |
| M9 | The false-positive rate of the drift check under load | X14 | whether it is offered on |
| M10 | The size and churn of the progress row with a realistic GTID set (many intervals), as delta and as full copy | SC1 with a MySQL-like set | `cdc.positionFullEvery`; whether the progress row needs a table of its own |

## 27. Build order

Each step ends with what it delivers and how it is verified. The contract revision (0.x.0), the migration (NNNN_p25_cdc), the exclusion codes (`KX-P25-A`, `KX-P25-B`), the ADR number and the extension versions (none) are **taken at the merge** from the allocation table of the integration plan, in turn with the phases that add to the same files; this phase writes against the last revision on the branch at its merge and adds only.
**Gating**: phase 24's trials V4 (the router carries the applier's role) and S1 (throughput) decide whether anything of this phase that writes can be built (T-j, R-P24-3); step 0 repeats them on the CCE. If they fail, this phase waits as phase 24's incoming direction does, and **nothing of it can ship**, because every part of it writes through the router.

| # | Step | Delivers | Verified by | The owner's estimate |
|---|---|---|---|---|
| 0 | **The trials**: V4 and S1 of phase 24 (on the CCE); X1 to X14, R1 to R6, J1 and J2, L1 to L7, P6 (section 28), the SBOM and the licence check, the build tool choice and the lock file | answers written into this document; the Debezium line, the Java baseline, the connector versions that are offered; the licence decisions; **P25-3 and P25-4 have answers** | the trial reports | (part of the estimates) |
| 1 | An ADR for the decisions (the CCE and its position kinds, the mirror guard and what it does not bind, the runner as a socket-activated unit without a new privilege, the drivers directory, the retention rule) | a reviewed ADR; the contract draft and the migration against the last numbers | the review | |
| 2 | **The CCE and the applier core**, built **with phase 24's applier** (F1): `internal/cce`, `internal/applier`, the positions, the `ProgressStore`, the native adapter producing CCE | phase 24's incoming direction on the CCE; **the mirror's applier is the same code** | tests 1 to 3 of section 25, SC1 | applier generalised and mirror mode (steps 2 and 4 together): 2 to 3 weeks |
| 3 | **Packaging of the optional package**: the split for it (if phase 16's later increment has not), the units, the user, the launcher with a **stub runner** that speaks the protocol, the driver script, the SBOM; the helper installs the set | a package that installs, starts nothing, and a stub the keeper can talk to | test 15, the helper's set tests | packaging: 2 to 3 weeks |
| 4 | **The mirror (PostgreSQL, native)**: the migration, the settings, the source and mirror records, the guard and its audit, the states, pause, stop and release, the observers, the keeper, the incremental snapshot with logical messages, the preflight, the contract, the CLI and the console for it | **a permanent mirror of a PostgreSQL source with no JVM** | tests 16 to 25 for PostgreSQL | mirror mode: in the estimate of step 2; snapshots: 1 to 2 weeks |
| 5 | **The runner** (Java): the engine, the classpath, the offset store, the properties, the CCE conversion, the window and the back-pressure, the canary, the signal and notification channels, the supervision; with **MySQL and MariaDB** first | the first Debezium kind | tests 11 to 14, 16 to 27 for MySQL and MariaDB, SR1 | runner: 3 to 4 weeks; MySQL: 2 |
| 6 | **SQL Server** | the connector, its preflight, mapping and trials | the same, for SQL Server | 2 weeks |
| 7 | **Oracle** (LogMiner; LOB columns only if X4 allows) | | the same, for Oracle | 3 to 4 weeks |
| 8 | **DB2** | | the same, for DB2 | 3 weeks |
| 9 | **Console, REST and CLI** complete for all kinds; the guide chapters, the limits, the wiki | | the documentation rules, the console and CLI tests | 3 to 4 weeks |
| 10 | After the first release, if the owner asks: the **cutover**, the refresh in place of a table, adopting a change of structure, a native MySQL connector in place of Debezium for MySQL, Kubernetes, the console upload of drivers (refused by the rule of section 12 unless the owner changes that rule), a binary frame | | their tests | |

**What this design changes in the owner's estimates.** The estimates add to about 21 to 27 weeks (the owner's "5 to 6 months"); this design adds **no new item** but moves two of them: **step 3 (the split of the packages)** is a prerequisite that phase 16 moved to a later release and that the estimate for packaging may not include, and **the guard and its audit, the drift check and the live-structure poll** are part of "mirror mode" and "the connectors" and are the parts most likely to run over. The PostgreSQL mirror (step 4) can ship **before the runner exists** (nothing in it needs a JVM), which is the staging that question P25-1 proposes.

**Taking turns with other phases**: the contract and the migration with phases 22 to 24 (the one allocation table); the exclusion function and trigger of its own; phase 22 (the `endMirrors` row and the restore epoch), phase 23 (the refusal by `database`), phase 19 (the allow-list and the warning), phase 20 (`giveWayKinds`), phase 21 (the container setting). Each is a one-line addition on the other phase's side and is listed in "relies on" below.

## 28. Open points

### Questions for the owner (the questions file of the phase, ids P25-1 and later)

| Id | Question | Recommendation |
|---|---|---|
| P25-1 | The release, and whether the first release carries all sources or stages them | after phase 24's, staged: PostgreSQL mirror and the runner with MySQL and MariaDB first, then SQL Server, Oracle and DB2 as each passes its trials |
| P25-2 | The order of the connectors, and whether Oracle ships without LOB columns | MySQL and MariaDB, SQL Server, Oracle, DB2; Oracle without LOB columns unless X4 shows them correct |
| P25-3 | The licence route for MySQL's driver | not shipped until the legal reading; user-supplied like Oracle's until then |
| P25-4 | The Java runtime: the distribution's own package as a dependency, or bundled | the distribution's package |
| P25-5 | What "read-only for everyone" means for a database superuser | accept: bound every other role, stop accidental superuser writes, detect catalog changes; no bypass is claimed to be impossible |
| P25-6 | Whether a truncate on the source is applied to the mirror by default | applied and journaled |
| P25-7 | Whether a cutover (a mirror that becomes a migration) is in the first release | later |
| P25-8 | What a re-snapshot costs the readers of a table (empty first, or refreshed in place) | empty first in the first release; refresh in place later |
| P25-9 | Self-managed sources only, or also cloud-managed ones | self-managed first |
| P25-10 | Whether the product may ever write to a source (a PostgreSQL logical message, a signal table, Oracle's flush table) | ask per mirror by a named acknowledgement; no write without it (the conservative behaviour in force now) |
| P25-11 | What happens to the rest of a source transaction when one of its tables is blocked | pause the whole mirror (in force now); `skip` only if chosen |
| P25-12 | Whether a mirror target with durability `async` may ever be accepted | refuse (in force now) |
| P25-13 | What happens for a source whose connector does not report truncates | refuse unless acknowledged or the drift check is on (in force now) |
| P25-14 | A promise to ship security updates for the Java runtime path, Debezium and the drivers | a Debezium line pinned per release and a patch release for a fix of the pinned jars; the JRE through the distribution |

### Needs verification (each names the trial; none is presented as fact above except where marked)

| Trial | What it settles |
|---|---|
| V4, S1 (phase 24) | the router carries the applier's role; the throughput of the applier (gating) |
| X1 | MySQL connector: binlog and GTID prerequisites, read-only incremental snapshot, compressed binlog, virtual columns, privileges, resume at a transaction boundary |
| X2 | SQL Server connector: Agent and edition checks, capture instances, privileges, read-only incremental snapshot, the cleanup job |
| X3 | MariaDB connector: its module, GTID domains, privileges, read-only snapshot |
| X4 | Oracle connector: supplemental logging, the connector's own write, LOB mode, strategies and DDL detection, commit SCN ties, truncate events |
| X5 | the incremental snapshot's resume by an additional condition, with the connector's own snapshot keys removed from the seeded token, and a crash between a chunk commit and the token commit |
| X6 | DB2 connector: ASN setup, retention, key updates, LOBs, truncates |
| X7 | the canary and the edge values of every row of section 10 per kind |
| X8 | `pg_logical_emit_message` privilege and the `messages` option on 18 and 19 as sources, the watermark procedure under load |
| X9 | the source's statement log shows only the allowed set |
| X10 | the unit's sandbox with a real JVM and every connector; the address filter; **that the runner user cannot create, rename or delete anything outside its state directory (the drivers tree and manifest included) and that `StateDirectory=kingres-cdc/state` leaves the parent owned by root**; `kingresd` reads the manifest |
| X11 | the guard on distributed tables: the trigger on the parent, moves, splits, rebalances, the online operations, `moveSchema`, **a server added followed by a rebalance onto it** (the roles, schema, function and trigger must be there before a bucket lands), that the split's `SECURITY DEFINER` capture function works with the owner's revoked rights, that the login role without a password is admitted on the nodes and no other way, and that a `BEFORE ROW` trigger of a distributed parent runs on the node that stores the row |
| X12 | the privileges against `pg_write_all_data`, owner revoke, `MERGE`, `COPY` on 18 and 19 |
| X13 | `INSERT ... ON CONFLICT` through the router on distributed and reference tables |
| X14 | the drift check's false positives under load |
| R1 to R6 | Debezium (R3 includes: the offset after the `END` as a resume point, a heartbeat while a long transaction is open on Oracle and SQL Server, the `END` event count against the events received): the property names of the pinned line, the Java baseline and line, offsets and resume, snapshot modes, read-only incremental availability per kind, transaction metadata per kind |
| J1, J2 | the JVM on a socket-activated standard input; the peer's credentials |
| L1 to L7, P6 | the licences of section 12 and the JRE packages per platform |

### Relies on other phases (for the integrator)

| On | What |
|---|---|
| 24 | its gating trials V4 and S1; the applier built against the CCE with a `ProgressStore` (step 2); the private-name and `endTransfers` rows left as they are |
| 16 | the credential store open for another secret kind (F4: the gate names the bind password today), and the optional-package split for the first optional package (step 3) |
| 19 | the helper installs a set with this package; the allow-list during `mixed` (`cdc.stop`, `cdc.abandon`); the warning in its preflight |
| 20 | `giveWayKinds`: every `cdc.*` kind is "known not to matter" |
| 21 | the setting that says a cluster was formed by the chart |
| 22 | `restoreEpoch`; the `endMirrors` row beside `endTransfers`; the refusal of a database restore while a mirror exists |
| 23 | the refusal of `database.clone`, the snapshots, `reopen`, `drop` and `update` while a mirror is active, by the input field `database` |

### Limits of the first version, said in the guide

Tables need a primary key (or are append-only); a structure change stops that table until it is re-snapshotted; a re-snapshot empties the table first; a source's log lost needs a new snapshot; a database superuser can still write a mirrored table deliberately, and a bypass is detected only at the catalog level and by the optional drift check; a source's truncate is not seen by a connector that does not report it; the four Debezium kinds need a JVM and the package on every server; Oracle's and DB2's drivers (and MySQL's until decided) are supplied by the administrator, on each server; Oracle LOB columns are not carried; no cutover; no Kubernetes; self-managed sources only; the mirror is not a backup and not a global snapshot.

## 29. Differences from the requirements and the architecture

| Point of the requirements | What this design says | Why |
|---|---|---|
| "Initial copy ... the watermark method of DBLog, as Debezium's incremental snapshot implements it" | Both: an initial snapshot and the incremental one; the incremental one's **watermark writes nothing** for PostgreSQL (a WAL message) and MySQL with GTID, and needs **one signal table that the source's administrator makes** for the others unless the pinned line has a read-only mode (acknowledged, never created by the product) | section 7 |
| "The mirrored tables are read-only for everyone but the applier" | Bound by privileges for every non-superuser, with a guard trigger that also stops an accidental superuser write; a **deliberate superuser** can still write, and that is detected, not prevented (no core patch) | section 6, C6, P25-5 |
| "Source credentials in the shared credential store" | The store exists but its gate is closed in 0.3.0; this phase needs it open for another secret kind | F4 |
| "Drivers supplied by the user are verified" | A root-run script records the digest; there is **no upload through the console** | section 12 |
| "The Debezium runner runs under its own sandboxed systemd unit" | Socket-activated, one JVM per mirror, started by connecting to the socket; `kingresd` is given no privilege and its unit does not change | section 13 |
| "Structure changes: the mirror of that table stopped and reported" | As written; plus a **poll of the live structure**, because two connectors cannot see every change | C8 |
| "Source log retention: stops loudly and offers a fresh snapshot" | As written, with a heartbeat that keeps the position moving and a headroom alert before the loss; **nothing can prevent the loss** for the four Debezium kinds | section 11 |
| "A cutover may be an option" | Not in the first release; the hook is described | section 6 |
| "Kubernetes: where the runner runs in a pod cluster" | Refused in the first release; what a later increment needs is named | section 22 |
| "Performance: a throughput gate like S1" | SC1 is S1 run on the CCE (one trial serves both), SR1 per connector | section 26 |
| "The release: not decided" | A question (P25-1), staged | section 28 |
