<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Mirroring and migrating from other databases (change data capture, phase 25)

This page is for the administrator who wants to keep a table or a database of **another** database server mirrored into a KingresDB cluster, and later to turn that mirror into a finished migration. The sources are PostgreSQL (15 to 19), MySQL, MariaDB, SQL Server, Oracle and Db2. The design is [../design/cdc-phase25.md](../design/cdc-phase25.md); the decisions are [ADR 0063](../adr/0063-change-data-capture-is-one-release-for-six-sources-with-a-bundled-java-runtime-and-a-cutover-for-every-source.md).

**State of this page.** Phase 25 is **not released**: it ships in one release for all six sources (planned after 0.4.0), and the release does not go out until every source has passed its trial. This page is written from the design and from the trials of the **runner**, the Java program that reads the four non-PostgreSQL sources. Everything it says about what a source needs and what it cannot carry was seen in a trial unless it carries the word **not tried**. How the console and the REST operations present the mirror is described in the design (sections 16 and 19) and in the console when the release is built; this page does not repeat them. Times and figures are from trials on a developer machine against one container per engine, not from production.

## What a mirror is

A mirror copies the selected tables of a source database into your cluster, first as one consistent snapshot, then by following the source's change log, **one source transaction at a time**: a transaction is applied whole or not at all, in the source's commit order. The mirrored tables are **read-only** for everyone except the applier. A mirror runs for months if you want; it can also end as a **cutover**, after which the tables are ordinary tables (see "Cutover").

What a mirror is not: a backup, a global snapshot across tables, or a way to write back to the source. **The product writes nothing to the source**, with one exception that you acknowledge (Oracle's flush table, below), and it never runs a statement that changes the source's settings, its logging or its capture jobs: the preflight prints the statements and you run them.

## What you install

- **PostgreSQL sources** need nothing more: the mirror reads the source through logical replication.
- **MySQL, MariaDB, SQL Server, Oracle and Db2** need the optional package **`kingres-pgNN-cdc`** (or the image variant `kingres:<version>-pgNN-cdc`) on **every server** of the cluster, because the leader of the mirror can move to any of them. It carries the reader (Debezium) and its **own Java runtime** (one vendor build of Java 21, a few tens of megabytes compressed); it does not use or depend on any Java you have installed. A fix of the runtime is a patch release of the package. The package never starts anything by itself: a reader starts when a mirror needs it, under its own system user and a sandbox, and holds the source's credentials only for as long as it runs.
- **JDBC drivers.** The SQL Server and MariaDB drivers are in the package. **The MySQL, Oracle and Db2 drivers are supplied by you**, on every server, because their licences do not let the project ship them (MySQL's until a legal check says otherwise): get `mysql-connector-j`, an Oracle `ojdbc` jar and IBM's `jcc` jar from their vendors and, as root on each server, run

  ```
  kingres-cdc-driver add --kind oracle /path/ojdbc11.jar --sha256 <the checksum the vendor published>
  kingres-cdc-driver list
  ```

  (`--kind` is `oracle`, `db2` or `mysql`). The script checks that the file is a ZIP archive, **never runs or loads it**, copies it into a root-owned directory and records its SHA-256. There is **no upload through the console**: a file the service could write would let a database superuser of the cluster put code into the reader, which holds the source's password. A mirror records the digest of the driver it started with; if the digest on a server differs, the mirror refuses to start there until an administrator acknowledges it. Trials used `ojdbc11` 23.5.0 against Oracle 23ai and `jcc` 11.5.9.0 against Db2 11.5. **Not tried:** `ojdbc8` against Oracle 19c.
- **The source's TLS.** The connection to the source is verified (`verify-full` or `verify-ca`) with the **root certificate you store with the source**. A wrong or missing root certificate fails loudly with the driver's reason, for every kind. **With no root certificate stored, MariaDB, Oracle and Db2 use the Java runtime's own trust store (never "trust anything").** The test switch that allows a plain connection is for the project's own trials and is not available in a release. **Oracle:** the runner connects with `tcps` to the listener's TLS endpoint (give that port) and trusts the root certificate you stored (it is made into a trust store file; **no Oracle wallet is needed on the reader's side**). **Db2:** the runner connects with `sslConnection` to the server's SSL port (`SSL_SVCENAME`) and trusts the stored root certificate. With `verify-full` the **host name you gave for the source must be in the server certificate** (its subject alternative names); a certificate for another name is refused (Oracle `ORA-17965`, Db2 `-20576`); with `verify-ca` the chain is checked and the name is not. Tried on Oracle 23ai Free and Db2 11.5.9 with a throwaway authority: the right certificate streams and snapshots, a different authority, no authority and (with `verify-full`) a certificate for another name are all refused, and nothing is read. Server-side TLS setup (the Oracle wallet and listener, the Db2 key database) is yours.
- **Self-managed servers only are tested.** Amazon RDS and Aurora, Azure SQL, Google Cloud SQL and Oracle on RDS differ in privileges and in how retention is set. They may work; the project has not tested them and support for them is best effort.

## What every source needs, and what the preflight reads

Before a mirror starts, the preflight connects with the source user, reads (never writes) the version, the settings, the privileges, the selected tables with their keys and types, and the log's retention, and tells you what the first snapshot will do to the source. A missing prerequisite is a **blocker** with the exact statement for you to run; a thing that only degrades the picture is a **warning**.

- **Every table needs a primary key**, or is mirrored as append-only if you say so. A table without a key is refused otherwise.
- **A change of a mirrored table's structure** (add, drop or change a column) **stops that table** until you re-snapshot it; a re-snapshot empties the table first, so its readers see an empty table while it is reloaded.
- **A source's log that is gone** (purged before the mirror read it) ends the mirror loudly as `position_lost`; nothing resumes from a later position by itself. You re-snapshot.
- **Heartbeats** keep an idle source's position moving, so log rotation alone does not lose a quiet mirror. A mirror that is paused or slow while the source is busy is not helped by them: the source's retention is the clock, and the console shows the headroom.
- **A truncate of a source table** pauses the whole mirror by default until you decide (apply it, or exclude the table); `onTruncate = apply` makes the target follow. A source that does not report truncates is refused unless you acknowledge it or the comparison is switched on.

## Per source

### MySQL (8.0 and 8.4) and MariaDB (10.6 to 11.8; trials ran on 11.4)

| Item | What is needed |
|---|---|
| Binary log | `log_bin` on, `binlog_format = ROW`, `binlog_row_image = FULL`. MySQL also `gtid_mode = ON` and `enforce_gtid_consistency = ON` (without GTID the mirror needs the acknowledgement `no_gtid`, and a failover of the source then ends it). MariaDB has GTIDs always. |
| Permissions | `SELECT` on the tables, `RELOAD`, `SHOW DATABASES`, `REPLICATION SLAVE` and `REPLICATION CLIENT` (MariaDB: `BINLOG MONITOR` instead of `REPLICATION CLIENT`). **For the cutover reads add `PROCESS`** (MySQL and MariaDB): without it the list of open write transactions shows only the user's own, and the answer says so. The column defaults that use a MariaDB `SEQUENCE` are read with the `SELECT` the user already has. |
| Driver | MySQL: **you supply** `mysql-connector-j`. MariaDB: in the package. |
| Retention | `binlog_expire_logs_seconds` (MySQL default 30 days; MariaDB `expire_logs_days`, default never). Under `cdc.retentionMinSeconds` (one day) the preflight asks for the acknowledgement `short_retention`. The runner cannot read the oldest log's time by SQL, so the headroom for these two kinds uses the setting and the oldest file, and the observer says so. |
| Writes to the source | **None**: the incremental snapshot runs in read-only mode with the GTID. |
| What the snapshot does | A global read lock for a moment, or the least locking mode, and one long consistent read. |

Findings from the trials of types (every one is checked by the preflight or by the canary where it can be): `BIGINT UNSIGNED`, `DECIMAL(40,10)`, `DOUBLE`, `DATETIME(6)`, `TIMESTAMP(6)`, `TIME` from -838:59:59, `ENUM`, `SET`, `JSON` and binary types come across exactly. **Exceptions you must know:**

- **`FLOAT` is read with six significant digits by the snapshot** (the server's own text of a float) while the binlog is exact, so a `FLOAT` column can differ between the copy and later changes: use `DOUBLE`, or acknowledge the mapping.
- **A zero date (`0000-00-00`)**: MySQL turns it into `NULL` **silently**, MariaDB stops the snapshot loudly. The preflight counts zero dates in the selected tables; do not mirror them without cleaning them first.
- **`YEAR` value `0000`**: MySQL's snapshot reads it as `2000` while the binlog and the cutover verification read `0`, so the verification shows a difference; **MariaDB's driver cannot read it at all** and the snapshot stops with a Java `IllegalArgumentException`. Do not mirror a `YEAR` column that holds `0000` without cleaning it first.
- A value with a **NUL character** in a string is refused (`unrepresentable_value`), by design, because PostgreSQL text cannot hold it.
- `BIT(n)` arrives as n binary digits; MariaDB's `JSON` is its `LONGTEXT` alias.
- Not carried: tables without a key, spatial types and virtual generated columns (**not tried**), a binary log with transaction compression (**not tried**), tables with a generated invisible primary key. `MyISAM` tables are carried but are not transactional at the source.
- Time zones: a `TIMESTAMP` is carried as the exact UTC instant (tried with a server zone of +05:30). Non-ASCII text (CJK, emoji, right-to-left, combining marks, quotes and backslashes) is exact when the source's character set can hold it.

### SQL Server (2017 to 2022 tried; 2025 not tried; Standard, Enterprise and Developer editions; not Express)

| Item | What is needed |
|---|---|
| Edition and Agent | SQL Server Agent running: the capture and cleanup are Agent jobs, and Express has no Agent. |
| CDC enabled | `sys.sp_cdc_enable_db` on the database and `sys.sp_cdc_enable_table` on each table. **The product never runs them**; the preflight prints the statements. |
| Permissions | `db_datareader` on the database, membership of each capture instance's gating role (if it has one), `VIEW DATABASE STATE`. **For the cutover reads add `VIEW DEFINITION`** (without it a column default that uses a sequence is not found) **and `VIEW SERVER STATE`** (the list of open write transactions; without it the answer says it cannot read them). **Optional, for the monitoring only:** `SELECT` on `msdb.dbo.cdc_jobs` and `VIEW SERVER PERFORMANCE STATE`. Without them the mirror runs, the preflight shows a **warning**, the retention is reported as not readable and the head position comes from `fn_cdc_get_max_lsn`, which lags the log (the answer says so). |
| Captured columns | A capture instance holds the columns that existed when it was made. A column added later is **not captured** until a second capture instance exists; the mirror's structure check finds it and stops the table. |
| Retention | The cleanup job's retention (default three days). A cleanup that ran during a long stop makes the resume fail loudly as `position_lost` (tried: retention one minute, job run after 90 seconds). |
| Edge values | **`datetime2(7)` outside the years 1677 to 2262** (for example `0001-01-01` or `9999-12-31 23:59:59.9999999`) **arrives as `NULL` in the snapshot**: the connector's nanosecond count overflows. The cutover verification reads the real value and shows the row as a difference, so such a table cannot be cut over until the value is cleaned. Values inside the range are exact; whether a `datetime2` of a lower precision is affected outside that range was **not tried**. |
| Not carried | Tables without a key, `sql_variant`, `hierarchyid`, spatial types and `xml` unless acknowledged; memory-optimised tables; a `TRUNCATE` is refused by SQL Server on a CDC table. |

**Latency.** The capture job polls the log. With its default `pollinginterval` of 5 seconds a change reaches the mirror up to about 5 seconds after its commit; with the interval set to 1 second the trial measured about 1.2 seconds. The mirror cannot be faster than the capture job. **The capture job must be running.** `sp_cdc_stop_job` followed at once by `sp_cdc_start_job` is refused while the job is still stopping, and the job then stays stopped without any error: nothing is captured, the log cannot be reused and the mirror sees no change. After a stop, wait until the job is reported stopped (`msdb.dbo.sysjobactivity` has a stop time) and start it again, then check that the row has no stop time. **A transaction that is open for a long time** is delivered once, after the transactions that committed before it, and the heartbeat position stays below it (tried with an 80-second transaction). A write transaction held open on a captured table blocks the connector's initial snapshot: start the mirror first.

### Oracle (19c, 21c, 23ai; LogMiner; trials ran on 23ai Free, a CDB with a PDB; not tried: 19c, 21c, RAC, a non-CDB)

| Item | What is needed |
|---|---|
| Archive log and logging | `ARCHIVELOG` mode (needs a restart of the source, so you do it), minimal supplemental logging at the database level, and **all columns** (database level or per table). The preflight prints the statements. |
| Permissions | The connector's list: `CREATE SESSION`, `SET CONTAINER`, `SELECT` on the tables and on the `V_$` views LogMiner uses, `LOGMINING`, `EXECUTE` on `DBMS_LOGMNR` and `DBMS_LOGMNR_D`, `SELECT ANY TRANSACTION`, `FLASHBACK ANY TABLE`, `CREATE TABLE` in its own schema. **For the cutover reads add `SELECT ANY SEQUENCE`** (without it the identity and sequence counters are not read, and the catalog says so in `notCarried`) and, to list the triggers and the table sizes, `SELECT_CATALOG_ROLE` (without it the triggers of tables the user has no object privilege on are missing from the list, and the sizes are estimates). |
| **Writes to the source** | **The connector creates one table in its own schema and writes to it** (a flush table, so that LogMiner sees the redo). This is the only reader that writes by itself, so the mirror needs the acknowledgement **`connector_writes:oracle`** and the preflight prints the table. Without it the runner refuses to start (`property_rejected`). |
| Driver | **You supply** an Oracle `ojdbc` jar (`ojdbc11` tried). |
| LOB columns | **Oracle without LOBs.** `CLOB`, `NCLOB` and `BLOB` are not carried: an unchanged LOB arrives as the marker "unavailable", so a table with a LOB column is a **blocker** unless you **exclude the column** (acknowledged; the target table lacks it). `LONG`, `LONG RAW`, `XMLTYPE`, `BFILE`, object types, nested tables, `VARRAY` and virtual columns are not carried either. |
| Retention | There is no retention setting: archived logs stay until the deletion policy or pressure on the recovery area removes them. The headroom is read from `v$archived_log`. |
| Structure changes | In the trial the connector saw `ALTER TABLE ... ADD` and sent the new structure before the next row; a DDL from another container, `MODIFY` and rename were **not tried**. The mirror's own structure check is the net. |
| The snapshot | A flashback query as of one SCN: the undo must cover the snapshot's duration (`ORA-01555` otherwise); no table locks. |
| Latency | **Oracle has a lag floor of about 4 to 6 seconds** from commit to delivery under a steady load (LogMiner mines in cycles, and commit times have whole-second resolution); measured p99 5.5 s at 5,900 changes a second. Plan for 6 seconds, not for one. |

### Db2 for Linux, Unix and Windows (11.5; SQL Replication capture, not z/OS or i)

Db2 has the longest list of limits; read it before you choose it.

| Item | What is needed |
|---|---|
| The capture | The ASN capture program is running and each table is registered (change data table). **The product never runs the setup.** A table registered before the capture program ever ran stays **inactive (state `I`)** and is refused: register while the capture runs, then `ASNCDCSERVICES('reinit')`. |
| Logging | Archive logging on the database (`LOGARCHMETH1`). |
| Permissions | `SELECT` on the capture tables and the source tables, `EXECUTE` on the `ASNCDC` procedures the reader calls. **For the cutover reads add `EXECUTE` on `MON_GET_UNIT_OF_WORK` and `MON_GET_CONNECTION`** (the list of open write transactions; the capture's own sessions are left out) and `SELECT` on `SYSCAT` (the default for every user). |
| Driver | **You supply** IBM's `jcc` jar (11.5.9.0 tried). |
| Retention | The capture's `RETENTION_LIMIT` (default seven days) prunes the change data tables whether or not they were read. |

**Known limits of Db2 (from the trials):**

1. **A truncate is invisible.** The ASN capture does not log it, so the target keeps the rows. A Db2 mirror is refused unless you acknowledge this (`truncate_not_visible:db2`) or the comparison is switched on.
2. **A table with a `BOOLEAN` column is refused**: such a column stops the capture program **for every table**.
3. **`CLOB`, `BLOB` and `DBCLOB` columns** arrive as "unavailable" in every change (the snapshot carries them), so such a table is a blocker unless the column is excluded.
4. **`TIMESTAMP(12)` is cut to nine digits** silently by the connector: an acknowledged mapping (`timestamp_over_9`). `DECFLOAT` `NaN` or `Infinity` stops the snapshot loudly.
5. **Latency depends on the capture's commit interval.** The capture writes its change tables at its commit interval and the reader sees only what the capture has committed: with the default of **30 seconds** the tail of a burst arrives up to about 38 seconds after its commit, and the latency is 30 to 60 seconds. **Set `COMMIT_INTERVAL` to 1 second** on the capture (`UPDATE ASNCDC.IBMSNAP_CAPPARMS SET COMMIT_INTERVAL = 1`, then restart the capture) for a lag of about 5 seconds at 6,000 changes a second. The product never changes this setting; the preflight **warns** (it does not refuse) when the interval is above 1 second and it can read it.
6. **A key update arrives as a delete and an insert**, not as one update.
7. **The cutover level cannot be proved** (next section).

### PostgreSQL (15 to 19)

The same as the incoming live transfer ([live-transfer.md](live-transfer.md)): `wal_level = logical`, a role with `REPLICATION` and `SELECT`, free slots, and the source's own administrator's publication if you use one. A mirror keeps its slot for months, so the cap on retained WAL (`liveTransfer.maxRetainedWalBytes`) is the only protection of the source's disk: set it knowingly. A **failover of the source** loses the slot (unless the source made it a failover slot) and ends the mirror as `position_lost`.

## Target tables of the mirror

- A mirrored table is **distributed** or a **reference table** of your cluster. **A reference table is read-only by privileges only**: a distributed table also has a guard that fires for a write by any role, but a reference table has no guard (decision P25-16). Anyone you have granted write on a mirrored reference table can change it, and the mirror will fail its next comparison. The audit raises the alert **`cdcReferenceWritable`** when such a grant exists; do not grant it.
- A database **superuser can still write** a mirrored table deliberately; that is detected (at the catalog level and by the optional drift check), not prevented, because KingresDB does not patch PostgreSQL.

## Cutover: a mirror becomes a migration

**Counters the cutover sets.** The catalog read from the source finds, per mirrored table: MySQL and MariaDB `AUTO_INCREMENT` (and MariaDB columns that default to `NEXTVAL` of a `SEQUENCE` object), SQL Server `IDENTITY` and columns that default to `NEXT VALUE FOR` a sequence, Oracle identity columns and columns that default to `"OWNER"."SEQ".NEXTVAL`, and Db2 identity columns. **Db2 11.5 cannot use a sequence as a column default**; a sequence reaches a column there only through a `BEFORE INSERT` trigger (`SET N.COL = NEXT VALUE FOR schema.seq`), and the catalog finds that form. **A sequence that only application code or another kind of trigger uses is not found**: the triggers are listed as not carried, and you set such a sequence yourself. The next value read is the first number after the cached range, never below a value already handed out.

A cutover is offered for **every** source. You stop the writers at the source; the mirror catches up and **proves** it has seen the last committed change (the level); a quiet window follows in which no transaction of a selected table may arrive; the target is **compared** with the source (`counts`, `keys`, or `checksums`); sequences and identity values are set (with the margin `cdc.cutover.sequenceMargin`); the foreign keys among the mirrored tables are made; and on a second request the guard is removed and the tables become ordinary tables of the role you name. It creates no index and only the foreign keys among the mirrored tables, and it cannot finish over a failed comparison.

**Db2: the cutover by quiet window plus checksums (decision P25-17).** The Db2 reader has no heartbeat and its position moves only with data, so while the source is idle it cannot prove that it has read everything up to a given point. The cutover for Db2 therefore does not use the level proof. It needs the acknowledgement **`level_by_quiet_window`** and a comparison of at least **`checksums`**: you stop the writers, wait out a quiet window of `max(cdc.cutover.quietSeconds, 2 x the capture's commit interval + polling)` (**60 seconds or more** with the default 30-second commit interval), and the checksums decide. The runner answers a level request on Db2 with "unprovable" and never reads the capture's synchronisation point. For the other kinds the level is proved by the stream.

## Source retention and the loud stop

The product cannot change a source's retention, so for the four non-PostgreSQL kinds it **measures, warns and stops loudly**: the alert `cdcRetentionRisk` fires when the headroom is under half of the retention (critical under a fifth); a log that is already gone ends the mirror as `position_lost` and applies nothing; the console then offers the re-snapshot with its confirmation and an estimate. A paused mirror's clock is the same as a running one's.

## What a large transaction does

A source transaction is delivered to the cluster whole, in fragments of at most `cdc.frameMaxBytes` (8 MiB). The receiver keeps a transaction of that size in memory up to a few megabytes, and **above that writes it to a spool file in the state directory of `kingresd` itself**, counted against `liveTransfer.spoolQuotaBytes`; the file is removed when the transaction is acknowledged. A transaction larger than the whole quota ends the mirror loudly instead of waiting for ever. Tried: a 400,000-row transaction on MySQL arrived through the spool with every event, one file at a time, and the file was gone after the acknowledgement. The reader itself stops reading the source when its window of unacknowledged bytes is full (`cdc.inflightBytes`, default 32 MiB), so a slow target slows the source reader and does not grow its memory.

**Measured throughput** (one reader, 512 MiB heap, one developer machine, not a guarantee): Oracle delivers 12 to 15 thousand changes a second, but its commit-to-delivery lag has a floor of about 4 to 5.5 seconds under steady load (15 seconds and more when the source writes faster than the reader drains); Db2 delivers about 6,000 a second with a lag under 5 seconds only if the capture program's commit interval is lowered to 1 second (with the default 30 seconds the tail of a burst arrives up to 38 seconds late); MySQL delivers 31,500 and MariaDB 21,000 a second with a lag of about a second; SQL Server delivers about 8,000 a second with a lag of 1.4 seconds at the 99th percentile (the capture job must be running: check it before you blame the reader).

**Limits that came out of the review of the reader.**

- **A row must fit in a frame.** A change (or a row of a verification read) whose serialized size is above `cdc.frameMaxBytes` less a small margin stops the mirror with `row_too_large`, naming the table and its largest column. Raise `cdc.frameMaxBytes` and the frame bound of the reader's unit (see below) or leave the column out of the mirror. Sizes are counted in bytes of the frame, not characters.
- **A verification on SQL Server without snapshot isolation, and on Db2, is not one snapshot.** The count and the rows are read by separate statements under `READ COMMITTED` or cursor stability, so a commit between them shows as a difference. The answer carries `oneSnapshot = false`; such a verification proves something only when the writers have been stopped and the quiet window holds. On SQL Server `ALLOW_SNAPSHOT_ISOLATION` makes it one snapshot.
- **Snapshot marks are advisory.** A table that has rows is complete at its last snapshot row, never at the connector's "table scan completed" notice, which can arrive before the rows it counts.
- **A restart before the first heartbeat reads the snapshot again.** For the Debezium kinds the stream is resumed from the position of the last item that the mirror applied, and a mirror has none until the first transaction or heartbeat of the stream arrives (a heartbeat is sent every `heartbeatSeconds`, default 60, at least 10). The reader never resumes from the connector's own half-made snapshot position, so a mirror that is stopped, or whose server restarts, between the end of the snapshot and that first item empties its target tables and copies them again. On a large source plan for it: do not restart the server or the reader, and do not stop the mirror, until one heartbeat interval has passed after the mirror is streaming (a `heartbeatSeconds` of 10 shortens the window). A token at the end of the snapshot was considered and not built: it would resume from a position the connector has not declared complete.
- **Host names and the resolver.** The unit blocks the loopback addresses, and opens only `127.0.0.53`, the stub resolver of systemd-resolved. A server whose resolver is another loopback address cannot resolve a source by name: give the source by IP address or point `resolv.conf` at a resolver that is not on loopback. This has not been tried under a real systemd (the unit was started through socket activation only).
- **Settings and removal.** `HEAP_MB` in `/etc/kingres/cdc-runner.conf` must be between 128 and 1024 (the unit caps the service at 1536 MB); the reader says in the journal when it cannot read the file. Removing the package keeps the drivers you added with `kingres-cdc-driver` (RPM and Debian alike); the state directory, a cache, goes with an RPM removal and a Debian purge.

## When a mirror stops by itself, and what the settings do

**A failure that a restart cannot cure ends in a state with a code, not in a loop.** The reader of a source that cannot find its position (`position_lost`: a purged binary log, a lost slot) or whose transaction is incomplete (`txn_incomplete`) breaks the mirror and applies nothing; `position_lost` raises `cdcRetentionLost`. A value that cannot be represented (`unrepresentable_value`, `conversion_failed`), a row that does not fit (`row_too_large`), a refusal of the target (SQLSTATE class 22 or 23: `target_data_error`; class 42: `target_structure_error`), a transaction that cannot be planned (`plan_error`, a table without a key) and an anonymous transaction of a MySQL source whose `gtid_mode` is not `ON` (`anonymous_transaction`) pause the mirror with that code at the start of the state text and raise `cdcRunnerFailing`. Any other failure (a lost connection, a restart of the reader) is retried with a growing pause; **more than `cdc.runnerMaxRestarts` (default 10) in an hour pauses the mirror with `runner_failing`** and the last error. A mirror in a cutover cannot be paused by the system and is broken instead. A foreign key violation during a cutover (a writer that was not stopped) drops the foreign keys of the cutover and records `writers_active`; cancel the cutover and begin again once the writers are stopped.

**A structure change of the source blocks the table (rule C8).** The first structure of a table that the stream announces is recorded; a later one that differs (a column added, dropped, renamed, retyped or resized, a key changed) blocks the table with `structure_changed`, raises `cdcStructureChanged` and pauses the mirror (or, with `onBlockedTable = skip`, skips the table). **The detection is by the structure that the events carry; the poll of the live structure that the design describes (`cdc.structurePollSeconds`) is not built**, so a change that the connector does not report (a column added to a SQL Server table after its capture instance was made, some changes under Oracle's online catalog) is not seen until a re-snapshot. A retry or a re-snapshot of the table adopts the new structure; the target table must be made to fit by hand first.

**A large transaction goes through the same checks as a small one.** The gate (blocked and excluded tables, the truncate setting) and the activity record of the cutover read the spooled transaction event by event; its rows are not all held in memory. The spool file holds the raw rows of the source in the state directory of `kingres` (mode 0600, directory 0700) until the transaction is acknowledged; it is not encrypted.

**Exactly once at an equal commit order.** Oracle and Db2 commit orders are shared by several transactions; the progress row keeps the ids of the transactions it has applied at its order, so a restart that sends one of them again does not apply it twice. The first transaction of a stream is always above every snapshot order, however small the source's SCN or LSN is.

**Settings.** Every setting that is accepted does what it says: `maxMirrors` (a mirror over the limit waits for a free place), `runnerMaxRestarts`, `guardRepair` (off: the keeper only reports a broken guard; on: it repairs it, and tries again until the findings are gone), `guardAuditSeconds`, `snapshot.chunkRows` (also the reader's chunk size), `heartbeatSeconds`, `applyGroupTx`, `applyBatchRows` (rows in one statement of the applier), `applyMaxTps` (a ceiling on applied rows per second, 0 for none), `structurePollSeconds` (a PostgreSQL source's structure is read at this interval; the other kinds are told of a structure change by the reader itself), `frameMaxBytes` (the receiver's bound, passed to the reader at its start, 1 MiB to 64 MiB) and `inflightBytes` (counted in events, at 1 KiB an event). `maxTransactionBytes` belongs to another feature. **Not in 0.5.0** (removed from the contract, the console and the command line): `pauseDisconnectMinutes` (the reader is disconnected as soon as the mirror pauses), `snapshot.maxMBps`, `snapshot.workers`, `cutover.verifyWorkers`, `cutover.maxMBps`, `retentionPassSeconds`, `retentionMinSeconds`, `requireNoOtherSuperusers`, `drift.*` and `positionFullEvery`; the alerts `mirrorDiverged`, `cdcSourceLag`, `cdcDriverMissing` and `cdcDriverDiffers`. Raised: `cdcBehind` (from the lag the applier writes into the mirror's progress summary every few seconds), `cdcCutoverBlocked` (a cutover waits on a code) and `cdcPackageMissing` (a server that holds a mirror of a kind its package set cannot run).


## What is not done

Tables without a key; Oracle LOBs; a structure change without a re-snapshot; managed cloud services (untested); Kubernetes; a mirror as a backup. Nothing of phase 25 ships before all six sources pass their trials.
