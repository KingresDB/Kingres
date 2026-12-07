<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Backup and restore: design of phase 22

Status: first draft written 2026-11-29, revised the same day after an independent review (the `restore_command` exit codes, the archive of a restored cluster, `always` on the standbys, the exit from a full `pg_wal`, topology and timelines, the workers at promotion, sequences, the stream upload, retention, the key checks, deadlines, the pgBackRest claims), and revised again on 2026-11-30 with the owner's decisions B-a to B-q (the section "Owner decisions of 2026-11-30" below, and [ADR 0052](../adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md)), on the kingres-18 tree, and a third time on 2026-11-30 after a focused review of the parts rewritten for the owner's decisions (the WAL summarizer at promotion, the end of an archive recovery, the `.ready` files of a restore, sequences, the cluster recovery point, retention); nothing of it is built. This document is the first task of phase 22
([architecture.md](../architecture.md), section "Phase 22: backup and restore"), the design and the REST contract before any code
([ADR 0016](../adr/0016-go-backend-react-frontend-openapi-first.md)). The roadmap text of phase 22 is the requirement; this document implements it and
settles what it left open. The owner decided every question B-a to B-q on 2026-11-30; what is marked **[Needs verification]** was not
checked in this tree or against the tool in question, and names the trial that settles it (the trials that remain are T3, T4, T6 to T8, T14 to T22 and T25 to T27 in section 3.5, and T23 and T24 in section 26; the numbers of the trials of the alternative that was not chosen are not reused).
The facts about this repository were read on 2026-11-29 in the tree read for it; the facts about PostgreSQL were read in the source
of this tree (18.7, `src/`, `doc/`) and, where marked, in the variant of 19 (`git show origin/kingres-19:<path>`); the facts about pgBackRest, an alternative that was not chosen (section 3.2), are from
general knowledge and none was run.

In the text, **no number of another phase's claim is written as final**: the REST contract revision is `0.x.0 (taken at merge)`, the migrations are `NNNN_p22_<name>`, the exclusion codes are `KX-P22-A` to `KX-P22-D`, and the ADRs taken later are named by title; the real numbers are given when the phase is merged, from the one allocation table of the integration plan (`kingres/docs/design/releases-0.3-0.4-integration.md`). The last contract revision in this tree is 0.35.0 (`kingres/api/openapi.yaml:4`) and the last
migration is 0046 (`kingres/control-plane/internal/sysdb/migrations/0046_preload_task_exclusion.sql`); phases 19, 20 and 21 ship with release 0.3.0 and take their numbers before this phase can, because this phase ships after
0.3.0, as the first item of release 0.4.0 (owner, 2026-11-30, [ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)).

## Owner decisions of 2026-11-30

The owner answered the seventeen questions of this phase on 2026-11-30 and settled one contradiction the same day (the release, last row); after the review of the rewritten parts, the owner answered three more the same day (R-P22-1 to R-P22-3) and two cross-phase questions that touch this phase (R-INT-2, R-INT-3), recorded in the second-round table below. The decisions are recorded in [ADR 0052](../adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md). Where a decision differs from what this document had recommended, the text below says what changed and what it costs.

| Id | Decision | Where it applies |
|---|---|---|
| B-a | **PostgreSQL's native incremental backup** is the engine (`pg_basebackup --incremental`, WAL summaries, `pg_combinebackup`), with a repository layer written by the project: the helper `kingres-backup`, the repository format, an S3 client built on the existing `sigv4`, chain-aware retention and verification. pgBackRest is not used (the design had recommended it if trials passed) | 3 (rewritten), 5, 6.1, 8, 9.2, 10, 12, 28 |
| B-b | **Everything in one release**: restore of a cluster, of one instance, of a database and of a table ship together | 28, 1 |
| B-c | The repositories of the first version are **S3-compatible and a directory** (NFS and an attached disk are directories); Azure, Google Cloud and SFTP come later | 8 |
| B-d | **Phase 24 is the answer** to "another PostgreSQL as a target": no repository inside a database | 8.4 |
| B-e | **Both key custodies are offered**: the cluster holds the key with a recovery sheet (the default), or the administrator holds it (public-key, available because the engine is native); no key manager (KMS or Vault) in the first version | 8.5, 17 |
| B-f | Restore points **only around backups**: no schedule of its own by default. The owner's note: the schedule can be adjusted in the console after the feature is switched on | 11.2, 11.1, 21 |
| B-g | A lost cluster is restored **onto the same addresses only**; a move to new addresses is a documented manual procedure | 13.1, 13.7 |
| B-h | **One offered restart, no prepared option**: switching backup on stages the change and offers the restart of every instance; nothing prepares new clusters in advance | 9.3 |
| B-i | Verification **only on request**: no schedule, the product never starts a test restore itself. Consequence for the alert, below | 12, 7, 21, 23, 24 |
| B-j | A ledger table **may be restored alone**, labelled "not a ledger" | 15.5 |
| B-k | **Manual exit** (the local abandon, which works without the control plane) **and an optional automatic exit**, off by default, enabled only with a typed acknowledgement | 9.5, 7 |
| B-l | **`archive_mode = always` on every instance**; there is no `on` mode | 9.1, 9.2, 10.1, 25 |
| B-m | `archive_timeout` is **300 seconds** while backup is on | 7, 9.2, 14 |
| B-n | A cluster restore **always keeps the old data directories** side by side; there is no replace mode | 13.2 step 6, 13.5, 13.3 |
| B-o | An unencrypted repository is **allowed**, behind a plain warning in the console and the audit log; the default in the dialog is encrypted | 17 |
| B-p | **A full backup of every group starts automatically** as the last act of every restore | 13.2 step 16b, R19 |
| B-q | A restore point is taken **immediately before and after every backup run** | 11.2 |
| Release | Phase 22 ships in **release 0.4.0, as its first item**; phases 23 and 24 follow it in 0.4.0 and phase 17 (benchmarks and chaos) is the last item, run when the others are finished and before 0.4.0 is released ([ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)) | 28 |
| R-P22-1 | **The recovery point of a cluster is chosen at switch-on**: the switch-on dialog asks which restore points the site wants (only around backups, or also every N minutes or hours), shows the **cluster recovery point** each choice gives and the **pauses a day** it costs, and has **no pre-filled default**; the answer is stored as the schedule of kind `restorePoint` (or none) and stays adjustable in the console | 11.2, 18 (`enableBackup`), 21 |
| R-P22-2 | **If the setup cannot be given an existing certificate authority, the first release ships the guided manual procedure** for the identity step of a restore into an empty cluster; the restore steps stay automated (13.2 steps 6 to 17) and the console generates the checklist | 13.7, 21 |
| R-P22-3 | **Switching backup on requires a choice on a server whose WAL is on the shared WAL device**: an automatic exit level or a typed acknowledgement; the default of the automatic exit stays off (B-k) | 9.4a, 18 (`enableBackup`), 21 |
| R-INT-3 | **A total cap per minute on the barrier**: the barrier gate counts the time the commit barrier was held in the last minute and makes a new caller wait when the cap is reached; this phase builds the gate and the other phases use it; the cap is adjustable | 11.2a, 6.1, 7, 26, 28 step 10 |
| R-INT-2 | **0.3.0 ships the console upgrade of phase 19 with a backup confirmed by the administrator**; from 0.4.0 this phase's managed backup is the recovery from a failed upgrade (as 24 says) | 24 |
| R-P22-4 | **Compression of the archive: the default is gzip** (standard library), decided by the owner on 2026-12-01; zstd and lz4 are not available in this release and are refused with `ErrCompressionUnsupported` ("this compression is not available in this release"); zstd is added later; no new dependency | 7, 9.2 |
**What B-a changed in this document.** The engine was a choice with two implementations behind one interface, and the recommendation was pgBackRest if its trials passed. Now the native engine is the only engine: the repository layer of the former section 3.1 is the plan and not the fallback, section 3.2 describes pgBackRest as an alternative that was not chosen, the trials that were only about pgBackRest (T1, T2, T5, T9 to T13) left the build order, the column `engine` and the problem code `engine_mismatch` are gone, the helper never runs another tool, and every statement of the form "native only" is now simply true. **The cost, plainly:** the project writes and must prove, before the first backup can be trusted, the archiving helper, the repository format and its atomic publication, the S3 client (multipart, ranged read, list, delete, retries), chain-aware retention and verification. There is no tool with years of use under the project's backups; the defence against a backup that cannot be restored is the project's own test plan (section 26: a restore test of every kind on both majors, a restore under a write load, faults at every step) and the verification that an administrator asks for (B-i).

**What B-i changed, and the alert.** With no schedule, a backup is **unverified** until someone runs a test restore, and the product does not run one. The alert `noVerifiedBackup` ("the newest verified backup is older than N days", default 14) would then be open on every cluster that never asked for a verification, for ever: an alert that is always open teaches people to ignore alerts. **Decision: the alert is kept as a setting and not raised by default.** `alerts.noVerifiedBackupDays` has the default 0 (off); an administrator who runs verifications on a rhythm of their own (for example from a job outside the product that calls `kingres-cli backup verify`) sets it to 1..365 and then gets the alert. What replaces it as the default: the Overview shows the last verified backup, or "none", as plain information; every backup carries an "unverified" badge until it has been verified; the restore plan says whether a verified backup precedes the chosen point; the guide states that no backup is shown as verified unless someone has run a test restore, and how to ask for one. The alert `backupVerificationFailed` (critical) is unchanged: a verification that was asked for and failed is loud. Two things that depended on a verified backup were changed with it: the finishing of a major upgrade no longer requires a verified backup of the new major (it requires a complete one and offers "verify now", section 24), and there is no `verify` schedule kind (section 11.1).

**What B-f and B-q changed.** The default of 6 hours is gone: a cluster has **no schedule of restore points of its own**; its consistent targets are the two points around every backup run (B-q), and the one before an extension update. A cluster that takes one incremental backup a day has two restore points a day, close together in time around the run, and none between them: a cluster can be restored only to those moments (a time of day is never a target for a cluster, R6). The owner's note is kept: after the feature is switched on, an administrator can add, change and remove a schedule of restore points in the console (kind `restorePoint`, validated minimum 5 minutes), so a site that needs finer targets adds one.

**What B-l, B-n and B-h removed.** The `on` mode and the hole check after a promotion are not built (`archive.standbyMode` is gone as a setting). The `replace` mode of a restore is not built; the plan refuses a server without room for the old copy beside the restored one, and the administrator frees disk first. The `backup.prepare` option for new clusters is not built.

## Sources read

| Source | What it gave |
|---|---|
| `kingres/docs/architecture.md` (the section of phase 22 as it will be added) | The requirements, the facts that shape the phase, the owner's decisions B-a to B-q |
| `kingres/docs/guide/operator-guide.md` section 7, `guide/limitations.md` | What an operator does by hand today; what to back up outside the cluster; ADR 0025 flow |
| `kingres/control-plane/internal/pgconfig/policy.go`, `internal/instance/render.go`, `instance/quiesce.go`, `instance/preload.go`, `instance/standby.go`, `instance/manager.go` | The refused parameters, the managed file and its fixed block, the access rules, the scratch instance, the standby base backup, the instance directories |
| `kingres/packaging/deb/kingres.service`, `deb/build-deb.sh`, `rpm/` | The sandbox and what the packages carry |
| `internal/task/*`, `cmd/kingresd/internal.go`, `internal/scheduler`, `internal/sysdb/migrations/*`, `internal/failover/*`, `cmd/kingresd/mapfailover.go` | How tasks are claimed and run, pause and cancel, the exclusion triggers, the journal of the map group failover |
| `internal/anchor/sigv4`, `internal/anchor/worm/s3.go`, `internal/ledgeranchor/creds.go`, `egress.go`, `internal/staging` | The request signature, the S3 client's limits, the credential files and their holders, the egress guard, the sealed staging area |
| `contrib/kingres_shard/README.md` (restore points, dump and restore of a node, bucket moves, prepared transactions), `contrib/kingres_ledger/README.md`, `contrib/kingres_columnar/src/kc_storage.c` | The coordinated restore point and its limits; what a dump does to the ledger; how columnar writes WAL |
| `src/backend/postmaster/walsummarizer.c`, `src/backend/backup/basebackup_incremental.c`, `src/backend/backup/basebackup.c`, `src/backend/access/transam/xlogrecovery.c`, `src/bin/pg_combinebackup`, `src/bin/pg_basebackup`, `doc/src/sgml/backup.sgml` | The incremental backup of PostgreSQL, its preconditions and limits |
| `kingres/docs/design/memory-warmup-phase20.md` (as of `57cb581c1e`, a copy), `data-export-import.md`, `config-phase13.md`, `ledger-phase7.md` | The form of this document; the lessons on the WAL directory, restarts and credentials; the ledger anchoring |

## Contents

0. Owner decisions of 2026-11-30 (above)
1. Scope, decisions, what the phase does not do
2. Facts checked (this repository, PostgreSQL, third-party tools)
3. The engine (B-a): PostgreSQL's native incremental backup, pgBackRest as an alternative, the trials
4. The rules: mechanism and test
5. Pieces and where they live
6. Data model (system database)
7. Settings
8. Repositories
9. WAL archiving and the one restart
10. Backups
11. Restore points, schedules, retention
12. Verification by test restores
13. Restore of a cluster
14. Restore of one instance
15. Restore of one database and of one table
16. The ledger
17. Encryption and the key (B-e)
18. REST contract draft
19. Internal API
20. Tasks
21. Console
22. kingres-cli
23. Alerts, metrics, audit, roles
24. Upgrade and mixed versions (and 24a, in a container)
25. Failure modes
26. Test plan
27. Measurement plan
28. Build order
29. Open points

## 1. Scope, decisions, what the phase does not do

**What it delivers.** From the console and from `kingres-cli`, once an administrator has switched it on:

1. a **repository** of backups: an S3-compatible bucket or a directory (which is also how NFS and an attached disk are used);
2. a **WAL archive** of every shard group, managed by the feature (the four parameters stay refused on the Configuration page);
3. **full and incremental backups** of every group, taken from a standby where there is one, and of the files of `kingresd` that a restore needs;
4. **schedules, restore points on a schedule and retention**;
5. **verification** by test restores to a scratch place;
6. **restore** of a cluster to a restore point (empty cluster and in place), of one instance to the end of its WAL, of one database or one table to a
   point through a scratch restore, loaded under a new name.

**Decisions it implements.** The owner's requirement of 2026-11-29 (incremental backup and restore; S3, NFS, a disk and another PostgreSQL; like
pgBackRest; per database and per table; all of it in the console); the standing conditions of the brief (off until switched on; nothing restarts by
itself; gives way to moves, rebalances, table operations, failovers and upgrades; credentials encrypted and never shown again; audited; roles; the
command-line client kept current; both majors from one source; no core patch; no duplicate of a job KingresDB already does; no hosted CI).

**Decisions it takes from the owner** (the section "Owner decisions of 2026-11-30" above, [ADR 0052](../adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md)): the engine (B-a: PostgreSQL's native incremental backup), the order and the release (B-b: everything in one release, after 0.3.0), the repositories of the first version (B-c: S3-compatible and a directory), the meaning of
"another PostgreSQL as a target" (B-d: phase 24), the holder of the encryption key (B-e: both are offered), the restore points (B-f: only around backups, adjustable in the console; B-q: before and after every backup run), restore onto servers with other addresses (B-g: not in the first version), the restart that archiving needs (B-h: one offered restart, no prepared option), the verification (B-i: only on request), whether a ledger table may be restored by itself (B-j: yes, labelled), the cost an unfinished archive may have for a disk (B-k: a manual exit and an optional automatic one), `always` on the standbys (B-l: yes), the recovery point objective (B-m: 300 seconds), whether a restore may replace the old directory (B-n: never), whether an unencrypted repository is allowed (B-o: yes, default encrypted) and whether a full backup follows every restore automatically (B-p: yes). **No decision is left to the owner**; the technical items that need a trial are in section 29.

**What it does not do.**

- It does not restore **one group alone to an earlier point** than the others (it would break distributed transactions and the bucket map): a single
  instance is restored only to the end of its WAL (section 14); anything earlier is a restore of the cluster.
- It does not restore **a cluster to a time of day** that is not a restore point (there is no global snapshot; phase 8 gives atomic visibility, not a
  global snapshot). A single server that holds no distributed table may be restored to a time (section 15).
- It does not make a **logical backup** (the export and import of phase 14 stay as they are and say that they do not replace backups) and does not store
  a backup **in another PostgreSQL database** (section 8.4, B-d).
- It does not back up **standbys** (they are rebuilt from the restored primary), the **logs**, and **what an administrator keeps outside `/var/lib/kingres`**
  (the Configuration of the server, `/etc/kingres`: listed in the report as "not included", section 10.5).
- It does not replace **replication** (high availability is failover, [ADR 0021](../adr/0021-failover-in-kingresd.md)); a backup protects against
  logical damage and against the loss of every copy.
- It gives the service **no new access**: no capability, no root helper, no new writable path (the lesson of phase 20, rule R14 of section 4). The sandbox of
  `kingres.service` stays as it is.
- It does not **promise a restore time**. Section 27 says what is measured and how; the figures are measured in step 24 of the build and written into the
  guide with the machine and the size.
- It does not edit the **configuration of a running instance by a reload or restart that nobody asked for**: the one restart that archiving needs is
  offered and taken by an administrator (section 9.3).

## 2. Facts checked

### 2.1 This repository

Each fact has an identifier used in the rest of the text. Paths are below `kingres/control-plane/` unless they start with `contrib/`, `src/`, `doc/` or
`kingres/`.

| # | Fact | Where |
|---|---|---|
| K1 | The parameters `archive_command`, `archive_cleanup_command`, `restore_command`, `recovery_end_command` are refused on the Configuration page with the code `runsCommand`, `archive_library` with `loadsCode`, `archive_mode` as `unsafe` ("archiving needs an archive command, which cannot be set here, and without one every WAL segment is kept until the disk is full"); a name that ends in `_command` or `_library` of any extension is refused by name too. `archive_timeout` is not refused | `internal/pgconfig/policy.go:100-105, 126, 333-345` |
| K2 | The managed file never carries those commands: `RenderManaged` rejects them from `Extra` (`forbiddenExtra`). The file is laid out as: derived defaults, then `include_if_exists` of the override file (the Configuration page), then a **fixed block** that beats an override. `wal_level = logical` is in the fixed block | `internal/instance/render.go:265, 333-361, 372-379` |
| K3 | `pg_hba.conf` is rendered by kingresd: the rules of the other servers of the cluster by certificate (also for the pseudo-database `replication`: the standbys), then `local`/loopback rules of the service role `kingresd` with `scram-sha-256` for `all` databases (which does **not** match `replication`), then `local all all peer map=kingres_proxy`, then the administrators' rules. There is no rule that lets the service role open a replication connection. A planned switchover's hold rules keep `local` lines and every `replication` line | `internal/instance/render.go:93-95, 103-110`, `internal/instance/quiesce.go:28-45` |
| K4 | The service role `kingresd` is a superuser; a superuser has the replication privilege without the attribute (`has_rolreplication`: "Superusers bypass all permission checking") | `internal/cluster/globals.go:218`, `src/backend/utils/init/miscinit.c:739-746` |
| K5 | The unit runs as user `kingres`, `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`, `PrivateTmp`, `NoNewPrivileges`, an empty `CapabilityBoundingSet`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6` (so outbound HTTPS and NFS clients are not blocked by the unit), `SystemCallFilter=@system-service`, `KillMode=process` and `RemoveIPC=no`. A PostgreSQL instance is not a child that dies with kingresd; it runs in the unit with the same sandbox, so `archive_command` and `restore_command` run in it too and may write only below `/var/lib/kingres` and `/run/kingres` and in the private `/tmp` | `kingres/packaging/deb/kingres.service:4-12, 36-55, 80-110` |
| K6 | The instances of a server live below the data directory: `<root>/<id>/pgdata`, with the marker `kingresd-instance.json` and the role file `kingres-role.json` beside it; the first instance of a server is 1, the standby of group g is `100 + g`; a role changes with a failover and the directory does not | `internal/instance/manager.go:11, 36, 152`, `internal/instance/role.go:15-20`, `internal/instance/standby.go:120-146` |
| K7 | A standby is built with `pg_basebackup -X stream -S <slot> --checkpoint=fast -w` from the primary, authenticated by the certificate of the server | `internal/instance/standby.go:142-145, 367-370` |
| K8 | kingresd already starts **throwaway instances**: `Manager.ScratchStart` makes one below the manager's root, loopback only, no unix socket, `shared_buffers = 16MB`, removes it whatever happens, and `sweepScratch` removes the orphans of a kingresd that was killed (age limit 10 minutes) | `internal/instance/preload.go:185-262, 300-310` |
| K9 | Tasks: one sequential poll loop on the manager leader calls `Engine.RunOnce`, which claims one task and runs it to its end before it claims the next; a task started by a REST handler runs in parallel only because the handler calls `RunNow` in a goroutine of its own; a paused task is resumed with `Resume` and `RunNow` in a goroutine; a task that a new leader takes over is claimed **by the poll loop and runs inside it**, so a long step holds every other task of the cluster; the poll loop claims any `pending` task every 2 s; `SubmitHeld` creates and claims in one step so that no poller takes the task; one unfinished task per `(subject type, subject id)` (the unique index counts `pending`, `running` and `paused`); a task whose guard is held is claimed by nobody | `cmd/kingresd/internal.go:268-292`, `internal/task/task.go:613-665, 1378-1400`, `internal/task/pgstore.go:100-125`, `internal/sysdb/migrations/0001_init.sql:23`, `internal/ops/databases.go:168-175`, `internal/ops/dbimport_service.go:1909-1922` |
| K10 | A step may be `Interruptible` (only effective when the kind has a `Cancellable`), `NonIdempotent` with a `Recover`, `Irreversible`; a kind may have `Dynamic` steps, `OnFail`, `Cancellable`, `Committed` (a point of no return written with `SetMark`: the engine pauses instead of failing) and `CanceledNote`; `Pause(reason)` and `Skip(reason)` are returns of a step; `Env.ExtendLease` covers a step that makes the store unreachable on purpose | `internal/task/task.go:188-207, 244-260, 360-420` |
| K11 | A task can be **recorded** without being run by the engine (`Record`, `Settle`, `ReserveID`; written later under the id it announced when the database cannot be written at the time); a `FileStore` keeps tasks in a file for the setup task, which exists before the system database does; the failover of the map group has a **journal** under `<data-dir>/failover` that survives a restart of kingresd | `internal/task/record.go:20-62, 87-160`, `internal/task/filestore.go:20-60`, `cmd/kingresd/mapfailover.go:67, 114-124` |
| K12 | Exclusion between kinds is done in the system database by triggers under one advisory lock: `KX001`-`KX009` (migrations 0009, 0011, 0013, 0014, 0016, 0041, 0045, 0046). A failover (automatic or by an operator) and the restore of preferred primaries are **never refused** for a preload task, paused or wedged as it may be; the preload task copes by reading the topology before each restart. The automatic failover loop waits for `Unfinished()` (a task of the failover class) and has a cool-down of 5 minutes; `autoFailover.*` are rows of `cluster_setting` | `internal/sysdb/migrations/0046_preload_task_exclusion.sql:1-25`, `internal/failover/service.go:848`, `internal/failover/auto.go:20-75` |
| K13 | Periodic work is a `scheduler.Job{Name, Every, Jitter, Run}` registered with `Add` **before `Run`**; `Every` is fixed at `Add`; a job runs one pass at a time, on the leader only, with a term that guards its writes (`Term.Guard`) | `internal/scheduler/scheduler.go:53-64, 142-157, 255-270` |
| K14 | The request signature (AWS SigV4, header signing) is `internal/anchor/sigv4`: the payload hash is the one the caller passes (a hex SHA-256 or `UNSIGNED-PAYLOAD`); it does **not** do presigned URLs, chunked or trailing-checksum payload signing, double encoding, or credential discovery | `internal/anchor/sigv4/doc.go:12-30, 55-62` |
| K15 | The only S3 client (`internal/anchor/worm`) builds requests with a **whole body in memory** (`body []byte`), reads an answer up to a small limit, speaks PutObject, GetObject, HeadObject, GetBucketVersioning and GetObjectLockConfiguration (and a version listing and retention for Object Lock); it has no multipart upload, no ranged read, no list of a prefix with a continuation, no delete. It supports path style and virtual-host style and a custom endpoint | `internal/anchor/worm/s3.go:104-182`, `internal/anchor/worm/submit.go:317-398` |
| K16 | Credentials of an anchor target are a file `<ledger-keys-dir>/anchor/<id>.json`, mode 0600, in clear or sealed with AES-256-GCM under PBKDF2 of a passphrase file; they carry a **generation**; the leader gives a file to a holder with a lower generation; the type `anchor.Secret` prints as a placeholder in every format; the egress of the anchoring goes through a guard that allows only the configured `host:port` and refuses bad addresses | `internal/ledgeranchor/creds.go:26-60`, `internal/ledgeranchor/egress.go:43-125`, `docs/guide/operator-guide.md:243` |
| K17 | The staging area of the export and import is sealed with AES-256-GCM under a master key file (`<data-dir>/transfer.key`), has a quota and a reserve of free space on the file system, and an alert at 90 and 98 percent | `internal/staging/keys.go:1-40`, `internal/staging/doc.go:13-14`, `docs/guide/operator-guide.md:287` |
| K18 | `kingres.create_restore_point(name)`: map group primary, superuser; raises a barrier on every primary, waits (at most `node_timeout`) until no distributed transaction is between its first `PREPARE` and the end of its second phase, calls `pg_create_restore_point(name)` on every primary, lowers the barrier; the barrier falls with its caller and expires by itself after `2 x node_timeout + 10` seconds; **standbys get no restore point**; **a bucket move in progress comes back as it was** (`resume_bucket_moves()` undoes or finishes it); **sequences**: values handed out after the point are handed out again; **time**: the points of the nodes are made at slightly different moments; transactions whose second phase failed or was deferred are in the restored state as prepared and are resolved by `recover_prepared_transactions()`; a node with `wal_level = minimal` refuses. A restored map primary must claim the map group again with `promote_node(<its node id>)` | `contrib/kingres_shard/README.md:564, 3807-3850` |
| K19 | The control plane uses `create_restore_point` only before an extension update; it has no REST operation | `docs/architecture.md` phase 22 "Today" |
| K20 | A logical dump of a node holds that node's partitions (`d_b0001`) and the reference tables in full and nothing of the catalog; restoring it elsewhere gives plain tables and partitioned parents with only that node's partitions; `kingres_shard.enable_routing = off` is how a superuser writes the partitions of one node; `kingres.bucket_for(relation, value)` gives the bucket of a key | `contrib/kingres_shard/README.md:575, 1033-1066` |
| K21 | A bucket move is recorded in `kingres.bucket_move` with a phase (`preparing`, `copying`, `catching_up`, `switching`, `cleaning`); the switch is one two-phase transaction across the map group, the source and the target; logical replication slots are what the copy uses | `contrib/kingres_shard/README.md:2886-2910, 3036-3078` |
| K22 | `pg_dump` does **not** dump the ledger tables; a restored database has the triggers of its tables and a new, empty ledger, inserts into a restored ledger table fail, `ledger_verify` reports the capture trigger of an unregistered table; physical backups and `pg_upgrade` carry the ledger. A restored backup, a promoted standby and a template copy have the same chain identity (`chain_id`) until they diverge; restoring an older backup is detected only against an external digest | `contrib/kingres_ledger/README.md:1363-1368, 1660-1672, 2088-2094, 2825-2833` |
| K23 | A rolled-back or forked chain is a **diverged chain**: the leader stops signing that log, raises `ledgerChainDiverged`, keeps serving what it published; `POST /databases/{db}/ledger/chains/{shardGroupId}/acknowledge` (`kingres_admin`, typed confirmation equal to the database name, a reason) starts the task `ledger.epoch.start`, which closes the old epoch with the signed event `epoch-closed` and opens a new log | `docs/guide/operator-guide.md:239`, `kingres/api/openapi.yaml:5788-5812` |
| K24 | A restored **system database** holds fewer ledger checkpoints and events than were published (`published.json` in the key directory of every holder); the publisher refuses to sign and raises `ledgerSignerUnavailable` with a sixteen-digit confirmation; the operator writes the confirmation and a reason into `<ledger-keys-dir>/accept-restore` on the host of the leader; no REST operation exists for it; the logs fork against what was published and the signed event `restore-acknowledged` says so; every `kingresd` is restarted after the restore | `docs/adr/0025-restore-of-the-system-database-is-accepted-by-an-operator.md`, `docs/guide/operator-guide.md:199-216` |
| K25 | What an operator is told to back up outside the cluster: `pki/ca.key` and `pki/revoked.json` of the leader, the ledger signing keys and their passphrase file, the system database, `published.json` of every holder | `docs/guide/operator-guide.md:199-206` |
| K26 | A configuration change that needs a restart is **never applied by restarting on its own**: after the apply the parameter shows `pending_restart`, and the administrator restarts with `restartThisServerInstance` (`kingres_ops`, per instance) or with the task `config.restart` (`restartPendingInstances`, `kingres_admin`, `acknowledgeDowntime: true`, one server at a time, the order of the restarts decided by the pairs of values, stops at the first failure); `preload.update` restarts in the safe order, standbys first for an added library. A restart of a primary is downtime for its group | `docs/design/config-phase13.md:468-502`, `kingres/api/openapi.yaml:4554` |
| K27 | The staged install tree is copied whole into the package (`cp -a "${stage}${prefix}" ...`), so the server binaries of PostgreSQL (`pg_basebackup`, `pg_combinebackup`, `pg_verifybackup`, `pg_receivewal`, `pg_waldump`, `pg_dump`) are in `/opt/kingres/bin`; only `psql pg_dump pg_dumpall pg_restore pg_basebackup pg_isready pg_config` get a `kingres-` name on the `PATH` | `kingres/packaging/deb/build-deb.sh:73-90` |
| K28 | `kingres_columnar` writes its pages with `XLogRegisterBuffer(..., REGBUF_FORCE_IMAGE ...)` under its own resource manager (id 255 is planned), so its changes carry block references and a WAL summarizer sees them | `contrib/kingres_columnar/src/kc_storage.c:551, 695, 765, 1073, 1258` |
| K29 | `extguard` decides, with one query, whether a KingresDB extension in a user database can be trusted before the service role reads or calls anything in its schema; the session needs a fixed `search_path` (`cluster.SafeSession`) | `internal/extguard/doc.go:1-30` |
| K30 | Packages ship the whole install prefix; the version of the packages of the two majors is `<version>+pg<major>` | `kingres/packaging/deb/build-deb.sh:60-70` |
| K31 | Phase 20's design (not built) decided: a WAL directory below fixed mount roots, recognised by a marker beside `pg_wal` and not by the device number; the service gets no new access (one fixed root and no capability, [ADR 0051](../adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md), which supersedes the earlier capability design); a move of the WAL is a task `wal.move` that excludes failovers of its groups. A restored instance has an ordinary `pg_wal` directory; whatever phase 20 puts beside it must be put back by the restore (section 13.6). **Phase 20's guide sentence "KingresDB has no file-level backup of its own; a file-level backup must include the WAL root" becomes false when this phase ships: this phase's backup follows `pg_wal` as PostgreSQL does and the guide note of phase 20 is corrected then** | `kingres/docs/design/memory-warmup-phase20.md` section 17 |

### 2.2 PostgreSQL (18.7 in this tree; 19 where stated)

| # | Fact | Where |
|---|---|---|
| P1 | `archive_mode` is `PGC_POSTMASTER` (a restart); `archive_command`, `archive_library`, `archive_timeout`, `summarize_wal` and `wal_summary_keep_time` are `PGC_SIGHUP`; `max_wal_senders` is `PGC_POSTMASTER`. In 19 `archive_mode` is `PGC_POSTMASTER` and `summarize_wal` `PGC_SIGHUP` in `guc_parameters.dat` | `src/backend/utils/misc/guc_tables.c:1894, 2174, 3072, 3525, 4182, 4192, 5218`; 19: `guc_parameters.dat` |
| P2 | `summarize_wal` defaults to off; summaries are in `pg_wal/summaries` and are removed after `wal_summary_keep_time` (default 10 days, in minutes) | `src/backend/postmaster/walsummarizer.c:147-148, 1821-1850` |
| P3 | An incremental backup needs the summaries of every LSN from the start LSN of the prior backup to the start LSN of the current one; without them it **fails** (the server waits a while for missing files); it needs the manifest of the prior backup (`pg_basebackup --incremental=OLDMANIFEST`), checks the **system identifier** of the manifest, and the prior backup may be on an earlier timeline but must not need WAL beyond the point where the server left that timeline | `doc/src/sgml/backup.sgml:866-905`, `src/backend/backup/basebackup_incremental.c:341-460, 976` |
| P4 | In an incremental backup non-relation files are included whole, a relation file is sent in full when it was not in the prior manifest, when it is a free-space-map fork ("not properly WAL-logged"), when its size is not a multiple of the block size, or when the summary says the file was (re)created; otherwise only the changed blocks go | `src/backend/backup/basebackup_incremental.c:686-790` |
| P5 | On a standby, replay starts from the last restartpoint, so an incremental backup of a standby **can fail** when there was little activity since the previous backup; on a primary every backup triggers a checkpoint and the condition always holds | `doc/src/sgml/backup.sgml:940-949` |
| P6 | PostgreSQL has **no mechanism to know which backups are still needed** as the basis of a later incremental one; the user keeps track and must not remove an earlier backup that a later one needs | `doc/src/sgml/backup.sgml:915-931` |
| P7 | `pg_combinebackup` takes the backup directories oldest first and writes a synthetic full backup with `-o`; it modifies nothing but the output, with `--link`, `--clone` and `--copy-file-range` as options (in link mode a change of the output changes the inputs); it does not recompute page checksums (a change of the checksum state needs a new full backup); the source reads directories and has **no reader of tar files** (`grep` for a tar format finds nothing in `pg_combinebackup.c`; the same in 19) | `src/bin/pg_combinebackup/pg_combinebackup.c:134-136, 434, 773-785`, `doc/src/sgml/ref/pg_combinebackup.sgml:34-50, 299-310` |
| P8 | The backup manifest has `WAL-Ranges` (timeline, start and end LSN), the list of files with sizes and checksums, and a checksum of itself | `src/backend/backup/backup_manifest.c:232` |
| P9 | `pg_replslot` and some other directories are listed with their **contents excluded** from a base backup: replication slots are not in a backup | `src/backend/backup/basebackup.c:154-175` |
| P10 | `recovery_target_action = pause` (the default) is changed to `shutdown` when `hot_standby` is off; a paused recovery is a read-only hot standby: the server is up, accepts read-only sessions and has not been promoted | `src/backend/access/transam/xlogrecovery.c:1173-1176, 1895` |
| P11 | `archive_mode = on` archives only on a server that is not in recovery; **a segment that a standby receives by streaming gets `.done` at once unless `archive_mode = always`** (`XLogArchiveForceDone`), so a promoted standby **never archives what it received**, and a segment marked done is deletable and is recycled at the next restartpoint or checkpoint; with `always` the received segment is notified for archiving. Verified in this tree | `src/backend/replication/walreceiver.c:710-717`, `src/backend/access/transam/xlogarchive.c:570-590`, `src/include/access/xlog.h:99-104` |
| P12 | A hot standby needs at least the primary's values of `max_connections`, `max_worker_processes`, `max_wal_senders`, `max_prepared_transactions`, `max_locks_per_transaction` (so a scratch instance must not be smaller than the instance it was restored from) | `src/backend/access/transam/xlog.c` (`CheckRequiredParameterValues`), `docs/design/config-phase13.md` V11 |
| P13 | The interface of the incremental backup is the same in 19 (the options, the GUCs and their contexts); the sources differ by a few dozen lines (`pg_combinebackup.c`, `pg_basebackup.c`, `walsummarizer.c`, `basebackup_incremental.c`), the reading of which is a task of step 1 of the build | `git diff --stat HEAD origin/kingres-19 -- <file>` |
| P14 | **`restore_command`**: an exit status that is a signal or **above 125** is FATAL; **every other non-zero status is "file not available"**, and recovery goes on as if the end of WAL had been reached (`not_available:`). A helper that exits 1 on a network error therefore ends a recovery early and, with no target, the server promotes with a truncated history | `src/backend/access/transam/xlogarchive.c:255-278`, `src/common/wait_error.c:121-129` |
| P15 | The **history file** of a new timeline is notified for archiving only `if (XLogArchivingActive())` at promotion, and a completed segment gets `.ready` only `if (XLogArchivingActive())`; with the mode off at promotion neither is ever archived, and nothing notifies them later. During archive recovery a server with `archive_mode = on` archives nothing from restored files | `src/backend/access/transam/timeline.c:448-452`, `src/backend/access/transam/xlog.c:2485-2486`, `xlogarchive.c:571-580` |
| P16 | On a standby `pg_backup_stop` waits for the last WAL segment to be archived **only with `archive_mode = always`**; a standby cannot switch WAL | `src/backend/access/transam/xlog.c:9362-9372` |
| P17 | The three background workers of `kingres_shard` (recovery, term) and of `kingres_ledger` start at `BgWorkerStart_RecoveryFinished`, that is at promotion, and the recovery worker (default every `kingres_shard.recovery_interval` = 30 s, `sighup`, 0 disables) resolves prepared transactions and resumes bucket moves and table operations on its own; `deadlock_check_interval` (2 s, `sighup`, 0 disables) | `contrib/kingres_shard/src/recovery.c:1309, 1366`, `term.c:269`, `contrib/kingres_ledger/src/worker.c:439, 574`, `contrib/kingres_shard/README.md:1123-1124` |
| P18 | **A promotion waits for the WAL summarizer** when `summarize_wal` is on in the instance that is promoted, archiving is active, the end of WAL is not at a segment boundary and the last segment has neither `.ready` nor `.done` (the normal case of a standby that streamed the segment): `WaitForWalSummarization` has no upper bound while the summarizer makes progress and raises an ERROR only after six 10-second cycles in which it absorbed no record at all, which fails the promotion. The test is made on the promoted instance's own setting | `src/backend/access/transam/xlog.c:5372-5393`, `src/backend/postmaster/walsummarizer.c:704-790` |
| P19 | With `recovery_target_inclusive = off` recovery stops only when a record whose start is at or after the target LSN has been **read**; with `on` it stops after applying the first record whose start is at or after the target. A target at the end of the last archived segment is therefore never reached (the next record is in a segment that is not there) and ends in "recovery ended before configured recovery target was reached" | `src/backend/access/transam/xlogrecovery.c:2646-2655, 2814-2822, 1930-1936` |
| P20 | With `archive_mode = always` **every file that recovery restores gets `.ready`** (`XLogArchiveNotify`), and such a segment is not recyclable until it is `.done` | `src/backend/access/transam/xlogarchive.c:408-413, 566-583` |
| P21 | WAL is **not removed until it has been summarized** (`GetOldestUnsummarizedLSN` caps the segment that checkpoints may remove), so a summarizer that lags or is stuck fills `pg_wal` independently of the archive; `pg_get_wal_summarizer_state()` reports its position | `src/backend/access/transam/xlog.c:8024-8040`, `src/include/catalog/pg_proc.dat:12513` |
| P22 | `pg_basebackup` sends `WAIT 0` (no wait) only when WAL is included; with `-X none` the server runs `do_pg_backup_stop` with `waitforarchive = true`, which **waits without an upper bound**, in a loop with a warning every doubling of the time, until the last segment and the backup history file are archived (on a standby only with `always`) | `src/bin/pg_basebackup/pg_basebackup.c:1915-1921`, `src/backend/backup/basebackup.c:410`, `src/backend/access/transam/xlog.c:9355-9420` |
### 2.3 Third-party tools (general knowledge, none run; each is marked)

The S3 store is spoken to by the project's own client built on its signature code (K14), and an NFS share is a directory. Nothing else is assumed about a tool. pgBackRest, an alternative that was not chosen, is described in section 3.2 from general knowledge, with every claim marked.

## 3. The engine (B-a, decided: PostgreSQL's native incremental backup)

The owner decided on 2026-11-30 (B-a) that backups are made with **PostgreSQL's own incremental backup** (`pg_basebackup --incremental`, WAL summaries, `pg_combinebackup`, all from the same source tree as the server) and a **repository layer written by the project**, and not with pgBackRest. The first draft of this document laid out both ways and recommended pgBackRest if its trials passed; that recommendation is **withdrawn**. This section says what the layer is, what pgBackRest would have been and why it was not chosen, what the choice costs and how the cost is met, and which trials remain.

### 3.1 The repository layer of KingresDB

PostgreSQL gives the **blocks** (P3, P4), the **manifest** (P8) and the **recombination** (P7), and nothing else (P6). A product that stops there has no backup system. The
layer KingresDB writes is, in full, and **is the plan, not a fallback**:

1. **WAL archiving**: a helper that is the `archive_command` and the `restore_command`: compress, encrypt, checksum, upload with retries, confirm
   before it returns success, refuse a different content under the same name, fetch with a prefetch, handle `.partial`, `.history` and `.backup` files like segments
   (P15).
2. **A repository format** on S3 and on a directory: the layout, atomic publication (an object or a rename is the commit), a catalog of backups with their chain
   (which full, which incrementals, which timeline), a list that does not need a consistent `LIST`, a lock against two writers.
3. **Backup**: run `pg_basebackup` (P3) from the instance (or a standby), stream it to the repository **as files** (not tar, because P7 reads
   directories), with parallel transfer, resume of an interrupted upload, and the check that the WAL range of the manifest (P8) is in the archive before
   the backup is called usable.
4. **Restore**: download the chain, `pg_combinebackup` it (needs the disk of the chain **plus** the output unless `--link` is used on a disk that is thrown
   away, P7), write the recovery settings, run recovery.
5. **Retention** that understands chains (P6): expire a full only with the incrementals that depend on it, never the last verified one, never what a kept
   restore point needs.
6. **Verification** of the repository (every object against its checksum, every chain reconstructible) and of a backup (`pg_verifybackup` on the
   combined directory).
7. **An S3 client** with multipart upload, ranged GET, paginated LIST, DELETE, retries with back-off, request signing for bodies that are streamed
   (K14 and K15: the existing code signs whole in-memory bodies; `UNSIGNED-PAYLOAD` over TLS is a choice of the caller, multipart and listing are not
   written). The signer `sigv4` is reusable as it is; `worm/s3.go` is not (its body is a `[]byte` and it has no delete, list or multipart), so the client
   is new code built on `sigv4`.
8. **Encryption** (AES-256-GCM per object with a data key; the choice of the key's custody, section 17), including a way for the administrator to hold the
   private key (not possible with a symmetric key that the archiver must also have).

### 3.2 pgBackRest, an alternative that was not chosen

pgBackRest is an open-source (MIT) backup tool written in C. What follows is general knowledge, not a fact of this tree; none of it was run, and nothing in the design depends on it any more (each claim would have needed a trial; the trials are dropped, 3.5).

**What it would have given.** A repository format, resuming, parallel transfer, retention and a `verify` with years of use; a restore that resolves an incremental chain itself (no recombination step and no second copy of the data) and a delta restore that reuses the files already right; a selective restore of databases (`--db-include`); repositories on Azure, Google Cloud and SFTP besides S3 and a directory; backup types at the file level by timestamp and checksum, with block-level incremental in a later release.

**What it would have needed.** A bundled build per PostgreSQL major in `/opt/kingres/bin` (a new third-party component with its licence, its source pin and its release cadence, in the Debian and RPM trees and in `DEPENDENCIES.md`); one stanza per shard group, with a configuration file written by `kingresd` and rewritten at every failover; its own locks, which are local to each host and not shared by the servers of a cluster; a symmetric repository pass on every server; and a release of the tool that knows the control-file version, the catalog version and the WAL page magic of the major (PostgreSQL 19 of this fork has its own catalog version, `202610061` against `202506291` for 18, from `src/include/catalog/catversion.h`).

**Why it was not chosen** (the owner's choice, B-a): (1) **no new dependency and both majors from one source**: the product's second major would have waited for a third party's release, or shipped the other way; (2) **the key held by the administrator** (B-e) is possible only with an object format of the project's own, because pgBackRest's encryption is a symmetric pass that the archiver on every server must hold; (3) the repository credentials, the helper and the archive stay one sealed system of the project, with one set of tests; (4) the incremental backup of PostgreSQL finds the changed blocks from the server's WAL summaries without reading every file, where pgBackRest's incremental is file-level by default.

**What was given up** (the cost of the choice, section 3.3): maturity of the storage layer, Azure, Google Cloud and SFTP repositories (B-c), a delta restore, a selective restore of databases, and a restore of a chain without a second copy of the data.

### 3.3 What the choice costs and how the cost is met

| Cost of the native engine | How the design meets it |
|---|---|
| A large piece of new code (the helper, the repository format and its atomic publication, retention that knows chains, verification, an S3 client) that must be proven before the first backup is trusted | Built in steps 4 to 11 of section 28, each with its own tests (R4, R5, R10 and R11 have fault and property tests); the restore tests of every kind on both majors, the restore under a write load and the fault matrix (steps 12 to 15, 21) are release conditions |
| No tool with years of use under the project's backups: "a backup that cannot be restored" is the worst failure of a database product, and the project's code carries the whole risk | The project's own test plan (section 26); the **verification that an administrator asks for** (B-i), whose level 2 is a real restore and recovery to a scratch place, and the guide says to use it. With verification only on request, **no backup is shown as verified unless someone has run a test restore** |
| `pg_combinebackup` reads directories: a restore downloads the whole chain and needs disk for the chain plus the output (P7) | The plan computes the disk per server; `--link` on one file system when the downloaded chain is thrown away (T20); the plan refuses a server without room |
| No delta restore and no selective restore of databases | A table or database restore is a scratch restore of the whole instance (15); the optimisation of T16 is not promised |
| Only S3-compatible stores and directories in the first version (B-c) | Azure, Google Cloud and SFTP are later additions; a directory covers NFS and an attached disk |
| The S3 client is new (K15: the existing client holds whole bodies in memory and has no list, delete or multipart) | Built on `sigv4` (K14), tested against a fake and a real store (T4) |

### 3.4 The interface of the engine

Everything outside the engine talks to an interface of `kingresd` (package `internal/backup/engine`, one Go interface with **one implementation, `native`, and a fake that the unit tests use**; the interface keeps the rest of the design free of the details of the tools and is the seam for the tests):

```
type Engine interface {
    // Repository
    RepositoryInit(ctx, repo Repository, ident Identity) error      // create or adopt; writes/reads the identity, section 8.1
    RepositoryProbe(ctx, repo Repository) (ProbeResult, error)       // write, read, list, delete of a marker; throughput
    // Archive, per lineage (shard group)
    ArchiveCommand(inst InstanceRef, lin Lineage) (archive, restore string)  // the archive line the managed file carries (fixed, no user text); the restore line is a start option of a restore, never in a file
    ArchiveStatus(ctx, lin Lineage) (ArchiveState, error)            // last archived segment, gap, count waiting
    // Backup of one instance
    Backup(ctx, inst InstanceRef, lin Lineage, kind BackupKind, opts BackupOpts) (BackupRef, error) // full | incremental, from the instance given
    List(ctx, lin Lineage) ([]BackupInfo, error)                     // chain, size, WAL range, state
    Expire(ctx, lin Lineage, keep RetentionPlan) (ExpireResult, error)
    // Restore of one instance into a directory (a scratch place or the data directory)
    Restore(ctx, lin Lineage, ref BackupRef, target RecoveryTarget, dir string, opts RestoreOpts) error
    Verify(ctx, lin Lineage, ref BackupRef, level VerifyLevel) (VerifyResult, error)
}
```

Everything that the rest of this document describes (the topology, the restore points, the sequence of a cluster restore, the scratch instance, the
loading of a table, the ledger, the console, the REST contract, the alerts, the tasks) is written against these calls. A **helper** `kingres-backup`
(a small binary of the product, `/opt/kingres/bin/kingres-backup`; K27 says the package carries what is in the prefix) is the one program that `archive_command` and
`restore_command` name: it reads the sealed credentials and the state file of its instance (section 9.2), checks that the feature is
on for the instance, and does the push or the fetch itself. It has no network input and takes no text from a user. A server without it refuses to be part of a backup (section 24).

### 3.5 The trials that remain

Each is a script under `kingres/packaging/test` or a cluster test; **none has been run**. The numbers are kept from the first draft so that every reference stays valid. **Dropped with pgBackRest: T1, T2, T5, T9, T10, T11, T12 and T13** (several stanzas in one file, a stanza across a failover, a shared repository host or TLS server, `--delta`, encryption from the start of a stanza, `expire` against a chain, a bundled build, PostgreSQL 19 against the tool's version table); what they asked of the product is now asked of the project's own code by unit and cluster tests (R4, R10, R11, section 26). The risk that T13 was to settle, that the tool does not know the PostgreSQL 19 of this fork, does not exist for the native engine, which is built from the same source as the server (P13).

**Kept**, now about the native tools and the project's helper and client: **T3** the archive after a failover with `always` and with `on` (P11 says `on` does not archive what a standby received; the trial sizes the cost of `always`: upload volume and backlog of a standby); **T4** an S3-compatible store (the one the ledger tests use) and a directory repository on an NFS mount, with the new client: multipart, ranged reads, list pagination, delete; **T6** block-level incremental of a large table (stored size against the change); **T7** backup from a standby, with the forced `pg_switch_wal()` on the primary and the deadline that kills the child (P22); **T27** a restore to the end of an archive: the last complete record found with `pg_waldump`, `recovery_target_lsn` at its start with `inclusive = on`, the server pauses after applying it; with the last segment removed the restore is FATAL; **T8** restore of an incremental chain with `pg_combinebackup` and recovery to a named restore point with the pause action, and the timeline numbers against the archive's history; **T14** the replication connection of the service role with the access rule of 9.1, on both majors; **T15** a full run under the unit with no capability; **T16** a restore with only the files of one database and `ignore_invalid_pages`, an **optimisation** that is not promised, **never offered for a cluster restore, and only after every file of `global/` and of the target database was fetched and verified against the manifest**, because the switch can hide a missing page of the target database; **T17** columnar tables in an incremental chain (K28: backup, incremental, restore, compare); **T18** a restore point taken under a bucket move in each phase (K18, K21); **T19** the scratch instance at a paused recovery runs no worker that acts outside; **T20** the time of a scratch restore against the size; **T21** NFS: the user id of the service on several servers; **T22** the restart of archiving (section 9.3); **T25** the tar stream of `pg_basebackup` uploaded member by member (memory, order, the manifest last); **T26** a restore with a store that drops connections at random never ends early or promotes short (P14, 9.2).

**The variant of 19.** P13 says the interface of the incremental backup is the same in 19; step 1 of the build reads the few dozen lines that differ and runs T6 and T8 on both majors.

**Decision (B-a):** the native engine, with the costs of 3.3.

## 4. The rules: mechanism and test

Every rule has a mechanism that does not depend on a person being careful and a test that fails when the mechanism is removed. "Switch" means the row
`backup.enabled` of `kingres_cp.cluster_setting` (or the other rows named); a switch is **read from the system database at the moment of each decision**,
never cached in memory, so a new manager leader acts on the value that is there; an unreadable value **stops new work and closes nothing** (a running
task goes on to its next safe point; archiving, which does not depend on the system database, goes on).

| # | Rule | Mechanism | Test |
|---|---|---|---|
| R1 | **Off means nothing.** While `backup.enabled` is false there is no task, no session on an instance, no process of the feature on any server, no `archive_command` of the feature in any managed file, no helper started, no repository contact | One tick job (K13) registered at start (jobs cannot be added after `Run`) whose whole body is a `SELECT` of the switch and, when off, a `return`: one row read a minute on the leader, **the only thing the feature does while off** (stated as a bound, not hidden); every REST operation other than the reads of the settings answers 409 `backup_disabled`; the managed block is rendered only while the switch is on for the instance (9.1) | `TestBackupOffDoesNothing`: a cluster test with the feature off counts tasks, `pg_stat_activity` rows of the service role with the application name of the feature, processes under the unit, and files under `<data-dir>/backup` before and after a day of clock and shows none; a unit test that every operation but the reads refuses while off |
| R2 | **Switching on changes only what it says, and asks before it does.** The dialog and the API list every effect: the reload of the instances (for `archive_command`, `summarize_wal` and the access rule of 9.1), the one restart for `archive_mode` (offered, never taken, 9.3), the files written under `/var/lib/kingres/backup`; each effect is a step of the task `backup.enable` with its state | The task `backup.enable` has no restart step; the restart is `config.restart` that an administrator starts (K26) | `TestEnableHasNoRestart`: the task definition has no step of kind restart; a cluster test enables backup and checks that every postmaster's start time is unchanged |
| R3 | **Nothing restarts, fails over or changes a running instance by itself.** A restore restarts and replaces instances only on an administrator's typed confirmation for that restore; a verification restore never touches a live instance | The restore task requires the confirmation string in its input (13.2); the verification and the table restore start only scratch instances (K8) | Cluster tests: a verification and a table restore under write load leave the postmaster start times and the data directories' modification times of the live instances unchanged |
| R4 | **The WAL archive never loses a segment silently, never stops a primary without an exit that works without the control plane, and never lets a transient error read as "no more WAL".** The helper returns success only after the repository confirmed the object; a failure keeps the segment in `pg_wal`; **`fetch` has an exit-code contract** (9.2: 1 only for an authoritative "does not exist", above 125 for everything else) and no restore runs without an explicit end; unarchived WAL raises alerts at fixed levels (23) long before the disk is full; the **exits** are the local abandon of 9.5 (needs no system database) and the optional automatic abandon at a level (default off, B-k) | The helper; the state file; the monitor of 9.4; 9.5 | `TestPushConfirmsBeforeSuccess`; `TestFetchExitCodes` (a store that drops connections, answers 5xx, 403, corrupt bytes, a short read, a timeout: every one exits above 125; a 404 of a healthy store exits 1); a cluster test that fills a fake repository with refusals, checks the alerts and the growth of `pg_wal`, and abandons **with the system database stopped** |
| R5 | **One group is one lineage.** The unit of a repository is `(group id, system identifier)`; a failover continues the lineage on a new timeline; an instance that is re-created (new `initdb`) is a new lineage; a repository path is bound to one cluster by an identity file and refuses a different one | The identity of 8.1; the lineage key in 6.1 | `TestRepositoryIdentity`: a second cluster pointed at a used path is refused with `repository_belongs_to_another_cluster`; a failover test keeps one lineage and adds a timeline |
| R6 | **A restore point is the only target that is consistent across groups.** A time or an LSN is accepted as a target only for a database that has no distributed table, or for one group at the end of its WAL; the assistant refuses everything else with the reason | The planner of 13.1 and 15.2 reads which databases hold distributed tables (`kingres.*` catalog) and refuses | `TestTargetRules`: a table of every kind against every kind of target |
| R7 | **Backup tasks give way.** A backup, an expire and a verification never start while a failover, a restore of preferred primaries, a rebalance, a bucket split or move, a schema move, an extension update (and a major upgrade, when one is designed), a preload or a configuration restart is unfinished (new exclusion codes, 6.3); they never refuse one of them and **a failover never waits for the feature (R21)**; **it also refuses `cluster.upgrade` and the `mixed` state of phase 19**, and the kinds of phases 23 and 24 are added to the matrix by those phases (this phase relies on phase 23 listing `backup.*` and `backup.restore.*` in its closure exclusions and on phase 24 listing them in the transfer's); a failover that begins while a backup of that group runs ends the backup of that group (failed with `instance_role_changed`) at its next safe point; the restore point task waits for the switch of a move and gives up after a bounded time (11.2) | Triggers like `0046` (K12) with the kinds of this phase on the side that is refused; the step checks the role of its instance before each long action (the way the preload task does, K12) | `TestBackupGivesWay`: for every kind **named in the first row** of 6.3, a start is refused and, for a failover, a server operation, a configuration task and a rebalance, the other direction is not; the rows that other phases add (a clone, a transfer record) are taken from the matrix as they are, whatever their direction; a failover during a backup |
| R8 | **Credentials are encrypted, never shown again, never logged.** Credentials of a repository exist only as sealed files on the servers (8.5); the API accepts them and never returns them; the type of a secret prints as a placeholder in every format; error text passes the redaction of the existing code (the secret filter of `firstLines` in `instance/preload.go`, `anchor.Redactor`) | Section 8.5; the helper reads them only itself | `TestNoSecretInOutput`: a fuzz of every answer, log line, task detail, audit detail and alert text for a canary secret |
| R9 | **Every operation is audited**, also a denied or failed one; the roles are those of the standing conditions | Closed `AuditAction` members (23) | The existing contract test that every operation has an audit action |
| R10 | **A repository is proven before it is accepted** and again on a schedule: write, read, list and delete from **every server that can ever hold a primary**, and its identity | `RepositoryProbe` (8.2); the repository's state is `ready` only after the probe | `TestRepositoryAcceptance`: each failing step leaves the repository `unreachable` and writes nothing else |
| R11 | **Retention never deletes what a kept thing needs**: a full backup with its incrementals, the WAL from a kept backup to the next, the WAL a kept restore point needs, the last verified backup; and never while a backup, a verification or a restore reads that lineage | `Expire` is a separate task with the subject of the repository; the plan is computed from the catalog and **proved** against the repository's listing before anything is deleted | `TestRetentionKeepsChains`: random sequences of full, incremental, failed and verified backups; a property test |
| R12 | **A table or database restore never touches a live object.** It is loaded under a **new name**; the request has no field that can name an existing object, the planner refuses a name that exists and the last step checks again; "over the live object" is a later decision (the roadmap allows it when an administrator asks for exactly that; this first version offers no way to ask) | The request schema of section 18; the planner and the last step | `TestNewNameOnly` |
| R13 | **A scratch instance cannot act outside itself**: loopback only, no unix socket in the live directories, a **paused hot standby with an explicit target** (it is never promoted and never run without a target, so no worker that starts at the end of recovery runs: P10, P17), no logical-replication apply worker (`max_logical_replication_workers = 0`), `pg_hba.conf` that lets in only the one session of the loader; its size is bounded and its place reserved; it is removed whatever happens and orphans are swept (K8) | 15.3 | `TestScratchIsolated`: a network capture of a scratch restore of a node that held a bucket move and a subscription, **and of a verification restore without a restore point**, shows no connection to a live port (T19) |
| R14 | **No new access for the service.** No capability, no root helper, no new writable path, no setuid; a directory repository is a mount that the administrator made below `/var/lib/kingres`; the helper runs as the service user in the unit's sandbox | Section 8.3 checks the mount; the packaging test checks that the unit's access lines are unchanged | `TestUnitUnchanged`: the unit file has the same sandbox lines before and after |
| R15 | **Restore of the system database is run from outside it**: the task that restores a cluster cannot keep its state in the system database it replaces; it uses a **journal on the leader's disk** (the pattern of the map group failover, K11) and is **recorded** in the new system database when that is back | 13.4 | `TestRestoreJournalSurvivesRestart`: kill kingresd at every step of a cluster restore; it resumes from the journal |
| R16 | **Failover and the restore do not fight, and a restore holds up only what it must.** From the first step of a **cluster** restore (which stops the whole cluster) every server refuses to start an automatic failover, to take a new primary and to claim the manager role until the restore ends or is abandoned; from the first step of an **instance** restore **only a failover of that group** is refused and nothing else (a server that dies in another group is failed over as always, which is why the marker carries its scope); the marker is a file on each server that the failover loop and the leader election read locally | 13.3 | `TestFailoverStandsDownDuringRestore` |
| R17 | **A restore of an earlier state is never silent about the ledger.** The plan lists every ledger chain that the restore rewinds; the restored cluster has the chain marked diverged; the administrator acknowledges each (K23) or accepts the system database (K24) | Section 16 | `TestRestoreRaisesDivergence` |
| R18 | **Pause.** One switch, `backup.paused`, stops every task of the feature from starting and every running one at its next safe point; the archive does **not** stop (R4: stopping it loses WAL); a paused feature shows as such on every page | A check at the top of each task step | `TestPauseStopsTasksNotArchive` |
| R21 | **A failover never waits for the feature.** The WAL summarizer is on only in the instance that is the primary of its group, so a promoted standby has `summarize_wal = off` and does not wait for a summarizer (P18); the monitor keeps every other instance at `off` and alerts when one is not; a restore promotes with it off; **what a late or missing summary costs is a full backup instead of an incremental, never a held promotion** | 9.1a, 9.4, 13.2 steps 6, 9, 12 | `TestFailoverNotHeldBySummarizer` (a failover under a write load with the summarizer on at the primary, both majors: the time to promote equals the baseline), `TestSummarizerOffOnStandbys` |
| R19 | **A restore never ends early and never promotes a truncated history.** A recovery always has an explicit end (a restore point, or `recovery_target_lsn` computed from the archive's listing), so that a short archive is FATAL ("recovery ended before configured recovery target was reached"); a scratch never promotes; the first full backup after a restore is automatic; the explicit end of a recovery to the end of an archive is the **start LSN of the last complete record that lies inside the archive**, with `recovery_target_inclusive = on` (P19) | 9.2, 13.2 steps 6, 9, 16a, 16b, 15.3, 14 | `TestShortRecoveryIsFatal`; `TestRestoreToEndOfArchive` (an archive with a known last record: the restore stops after it and pauses, then promotes; with the last segment removed it is FATAL); `TestScratchNeverPromotes`; `TestRestoreEndsWithFullBackup` |
| R20 | **The archive after a restore is whole.** The restored instance is started with archiving **on and held**, so the history file and every segment of the new timeline are pushed, in order, after the release; the restore is not finished until the history file and the first segment are in the repository | 13.2 steps 7, 12, 16a | `TestHistoryFileArchivedAfterRestore` |

## 5. Pieces and where they live

| Piece | Place | New or changed |
|---|---|---|
| Engine interface (one implementation, `native`, and a fake for the tests) | `internal/backup/engine`, `internal/backup/native` | New |
| Repository clients | `internal/backup/repo` (S3 client on `anchor/sigv4`; directory client); the identity file; the probe | New |
| The helper `kingres-backup` (archive push, restore fetch, state file, sealed credentials) | `cmd/kingres-backup` | New; packaged in `/opt/kingres/bin` (K27) |
| Credential files and their synchronisation by generation | `internal/backup/creds` (the pattern of `ledgeranchor/creds.go` and `credsync.go`) | New, patterned |
| Catalogue and service (settings, repositories, lineages, backups, restore points, schedules, verifications, restores) | `internal/backup`, `internal/sysdb/migrations/NNNN_p22_backup*.sql` | New |
| Tasks | `internal/ops/backup_*.go` (kinds of section 20) | New |
| Scheduler tick | `cmd/kingresd/backup_sched.go` (one `scheduler.Job`) | New |
| Managed block for archiving, access rule for the service's backup connection | `internal/instance/render.go` (a typed field `Backup` of `ManagedSettings`; `forbiddenExtra` stays; one line in the hba) | Changed (small) |
| Scratch restore | `internal/instance/scratch_restore.go` (beside `ScratchStart` of `preload.go`) | New |
| Restore journal and fence | `internal/backup/restorejournal` (the pattern of `failover/journal`), a file marker read by `failover` and the leader election | New, patterned |
| REST, internal API, console, CLI | `kingres/api/openapi.yaml`, `internal/httpapi`, `internal/internalapi`, `kingres/web/src/pages/BackupPage.vue` and components, `internal/cli/commands_backup.go` | New |
| The coordinated restore point as a REST operation | `internal/ops` calls `kingres.create_restore_point` through a safe session | New use of an existing function |
| Packaging | the helper (no third-party component); no `tmpfiles.d` rule is needed (`kingresd` makes the directories below its data directory, as for the instances) | Changed |

## 6. Data model (system database)

Migrations of `kingres_cp`, written here as `NNNN_p22_backup.sql` and `NNNN_p22_backup_exclusion.sql`; the numbers are taken at the merge from the allocation table of the integration plan. Every table has
`created_at`, `updated_at` and an `actor`; secrets are never columns.

### 6.1 Tables

```
backup_repository(
  id bigserial pk, name text unique, kind text check (kind in ('s3','directory')),
  config jsonb not null,            -- endpoint, region, bucket, prefix, path style, CA bundle id | directory path; no secret
  cred_generation bigint not null default 0,        -- the generation of the sealed credential files (8.5); 0: none
  encryption jsonb not null,        -- {mode: 'none'|'shared-key'|'public-key', key_id text, created_at}; no key
  identity text not null,           -- the cluster id written in the identity file of the repository (8.1)
  state text check (state in ('new','probing','ready','unreachable','full','retired')), state_detail text,
  last_probe_at timestamptz, last_probe jsonb,       -- per server result and throughput
  cluster_default boolean not null default false     -- the repository a schedule uses when it names none
)
backup_lineage(
  id bigserial pk, repository_id bigint references backup_repository, group_id int not null, system_identifier text not null,
  state text check (state in ('new','archiving','chain_broken','retired')), first_timeline int, current_timeline int,
  archive jsonb,                    -- per instance: last archived segment, last failure, count waiting, observed_at
  unique (repository_id, group_id, system_identifier))
backup_backup(                      -- one row per backup of one group; the repository is the truth (13.2: rows are rebuilt from it)
  id bigserial pk, run_id bigint, lineage_id bigint references backup_lineage, label text not null,
  kind text check (kind in ('full','incremental')), parent_label text,   -- the chain: an incremental has its parent (P6)
  source_instance int, source_role text,            -- the instance directory id (K6) and its role
  start_lsn pg_lsn, end_lsn pg_lsn, timeline int, wal_start text, wal_end text,   -- P8: WAL-Ranges
  size_bytes bigint, stored_bytes bigint, files bigint, pg_major int not null,   -- the major that made it (24)
  state text check (state in ('running','complete','failed','expired','verifying','verified','verify_failed')),
  failure jsonb, verified_at timestamptz, verification_id bigint)
backup_run(                         -- one row per run over all groups (what a schedule or a click starts)
  id bigserial pk, task_id bigint, trigger text check (trigger in ('manual','schedule')), schedule_id bigint, kind text,
  repository_id bigint, restore_point_id bigint, state text, started_at, finished_at, totals jsonb, control_files jsonb)
backup_restore_point(
  id bigserial pk, name text unique, taken_at timestamptz, trigger text, schedule_id bigint, map_version bigint,
  nodes jsonb not null,             -- [{node_id, group_id, restore_lsn, timeline}] as create_restore_point returned (K18)
  moves jsonb,                      -- the bucket moves with their phase at that moment (K18, K21)
  prepared jsonb,                   -- the count of prepared transactions per node at the point
  state text check (state in ('taken','failed','expired')), repository_id bigint)
backup_schedule(
  id bigserial pk, name text unique, enabled boolean, cron text, timezone text,
  kind text,                        -- 'full','incremental','restorePoint','expire'
  repository_id bigint, options jsonb, next_run_at timestamptz, last_run_at timestamptz, last_run_id bigint)
backup_retention(repository_id bigint pk, policy jsonb)   -- fullCount, fullDays, incrementalPerFull, archiveDays, keepRestorePoints, keepVerifiedDays, abandonedBranchDays
backup_verification(id bigserial pk, backup_id bigint, mode text, state text, scratch jsonb, result jsonb, started_at, finished_at)
backup_restore(                     -- the plan and the state of one restore; never a secret
  id bigserial pk, task_id bigint, kind text check (kind in ('cluster','instance','database','table')), target jsonb, plan jsonb,
  confirm_digest text, state text, started_at, finished_at, result jsonb, journal_ref text)
backup_barrier_hold(id bigserial pk, caller text not null, raised_at timestamptz not null, held_ms int not null)   -- the gate of 11.2a; rows older than a day are removed
backup_state(key text pk, value jsonb)   -- the generation of the control-file keys, the last catalogue write of each lineage
```

`backup_backup`, `backup_lineage` and `backup_restore_point` are **caches of the repository**: the repository holds the truth (8.1 writes a catalogue object
beside every backup, restore point and archive timeline), and a task `backup.catalog.rebuild` rebuilds the rows from it (the first step of a restore into
an empty cluster, 13.2, where the system database does not exist yet).

### 6.2 Settings rows (`cluster_setting`, K12)

`backup.enabled`, `backup.paused`, `backup.settings` (the document of section 7).

### 6.3 Exclusion between kinds (the new codes)

Codes `KX-P22-A` to `KX-P22-D` (**placeholders**; the real codes come from the allocation table of the integration plan), under the same advisory lock
`lock_operations()` as `0046`. **The migration adds its own function and its own trigger** (`backup_task_exclusion`, the precedent of migrations 0041, 0045 and of phase 23) and its own rows to the one shared exclusion matrix of the integration plan; it **does not replace** `task_exclusion` or `task_exclusion_preload`, which other phases change too (a replaced function silently drops the rules of the phase that merged first). The rows of this phase are the table below the lists:

- `backup.enable`, `backup.disable`, `backup.run`, `backup.restorepoint`, `backup.expire`, `backup.verify` and `backup.restore.table` and `backup.restore.database` are refused (`KX-P22-A`) while a task of kind
  `server.add`, `server.remove`, `server.leave`, `server.failover`, `replication.restorePreferredPrimaries`, `config.restart`, `config.apply`,
  `preload.update`, `preload.check`, `rebalance`, a bucket split, a schema move, `wal.move` (phase 20), `backup.restore.cluster` or
  `backup.restore.instance` is pending, running or paused;
- server operations, configuration and preload tasks, rebalances and **`wal.move`** are refused (`KX-P22-B`) **while a cluster restore, or an instance restore of the same group, of this phase is
  unfinished**, and `wal.move` is also refused **while a `backup.run`, a `backup.verify`, a table or database restore or any restore is pending or running** (the other direction of the first list: a move stops the instance that a backup reads and
  that a restore replaces; phase 20 relies on this row); a stuck or paused backup never refuses a server operation, a configuration task or a rebalance, so that it never holds up an operator;
- `backup.restore.cluster`, `backup.restore.instance`, `backup.restore.rollback` and `backup.restore.cleanup` are refused (`KX-P22-C`) while any other task of this phase (except `backup.archive.abandon`) or of the lists above is unfinished, **`cluster.upgrade` excepted**: a restore of a cluster is the documented exit of a failed upgrade (24), its typed confirmation names the upgrade and **ends it** (the restored system database has no such task), so an unfinished or paused `cluster.upgrade` does not refuse it. This design relies on phase 19 allowing this one kind in the state `mixed` and in its stop state;
- a **failover and the restore of the preferred primaries are never refused for a backup, expire, verification or restore-point task** (the rule of
  `0046`), and are refused (`KX-P22-D`) **while a cluster or instance restore is running** (a failover over a restore is what R16 prevents).

The tasks of a table or database restore (`backup.restore.table`, `backup.restore.database`) start scratch instances and load through the ordinary
coordinator: they give way like a backup (the first list) and are not in the second. **Not excluded at all**: `backup.repository.probe`, `backup.repository.credentials` and `backup.catalog.rebuild` (they read or write files and the repository and never stop or change an instance, so they cannot hold up an operator), and **`backup.archive.abandon`, which is never refused by any trigger** (it is the emergency exit of 9.5 and must work during a failover or a restore). The restore point and the first full backup that 13.2 starts after a restore are steps and a submission of the restore task itself (13.2 step 16b).

**The rows of this phase in the exclusion matrix** (the kinds of phases 19 to 21 are in the tree when this phase merges; the kinds of phases 23 and 24 are added to the matrix by those phases and this phase's test iterates the matrix, so it covers them then):

| Kind (this phase) | Refused (code) while this is pending, running or paused | Never refused for |
|---|---|---|
| `backup.enable`, `backup.disable`, `backup.run`, `backup.restorepoint`, `backup.expire`, `backup.verify`, `backup.restore.table`, `backup.restore.database` | `server.add`, `server.remove`, `server.leave`, `server.failover`, `replication.restorePreferredPrimaries`, `config.restart`, `config.apply`, `preload.update`, `preload.check`, `rebalance`, a bucket split, a schema move, `wal.move` (phase 20), **`cluster.upgrade` (phase 19), and the state `mixed` of an upgrade read from `cluster_upgrade_state`**, `backup.restore.cluster`, `backup.restore.instance` (`KX-P22-A`) | a failover, a server operation, a configuration task (the rule of `0046`) |
| `backup.restore.cluster`, `backup.restore.instance`, `backup.restore.cleanup` | any other task of this phase except `backup.archive.abandon`, and the kinds of the first row **except `cluster.upgrade`** (`KX-P22-C`) | `backup.archive.abandon` |
| server operations, configuration and preload tasks, rebalances, **`wal.move`** (refused **by** this phase) | a **cluster** restore, or an **instance** restore **of the same group** (`KX-P22-B`); for `wal.move` also a pending or running `backup.run`, `backup.verify`, `backup.restore.table` or `backup.restore.database` (`KX-P22-B`) | a backup task never refuses a server operation, a configuration task or a rebalance |
| a failover and the restore of the preferred primaries (refused **by** this phase) | a **cluster** restore (every group), or an **instance** restore **of the group concerned only** (`KX-P22-D`): a failover of another group is never refused by an instance restore | a backup, expire, verification or restore-point task |

**Upgrade (phase 19).** `backup.run` and `backup.restorepoint` are **refused while an upgrade is unfinished and in the `mixed` state** (the first row): a backup that straddles primaries restarted by the upgrade would end a chain in the middle of it, and "a backup exists" must mean one taken before the upgrade began. Phase 19's allow-list of tasks that may run in `mixed` names "backup and restore points" only for the restore point that phase 19 itself takes in its step 3 (a WAL marker, not a backup); this design relies on phase 19 saying so. `backup.restore.cluster` **is allowed in the stop state of a failed upgrade**, as the documented exit (24).

**Live transfer (phase 24).** A cluster restore, an instance restore and a database or table restore into a database are refused while a live transfer of phase 24 that is not `finished` or `abandoned` exists for the cluster (cluster, instance) or for that database (table, database); the row is phase 24's (code `KX-P24-B`, which reads its own transfer record), and the preflight of 13.2 step 2 lists the transfers and accepts the request's `endTransfers: true`, which sets them to `broken` in the journal as written there. The restore epoch of 13.3 is the second line: a keeper that does not honour it is the failing case of `TestRestoreBreaksTransfer`.

**The input of the tasks of this phase.** Every task that acts in a database (`backup.restore.table`, `backup.restore.database`) carries the database it loads into in its task input as `database` (and `source` is not used), because phase 23's exclusion function `kingres_cp.task_databases(task)` and phase 24's rows read that one field and nothing else.

### 6.4 Unique subjects

One unfinished task per subject (K9): `backup.run` has the subject `cluster/backup`; `backup.restorepoint` `cluster/backup-restorepoint`; `backup.expire`
`repository/<id>`; `backup.verify` `backup/<id>`; `backup.enable` and `backup.disable` `cluster/backup-enable`; `backup.repository.probe` `repository-probe/<id>`; `backup.repository.credentials` `repository-credentials/<id>`; `backup.catalog.rebuild` `cluster/backup-catalog`; `backup.archive.abandon` `backup-archive/<group id>`; a restore of any kind, its rollback `backup.restore.rollback` and its cleanup `backup.restore.cleanup` all have the subject `cluster/backup-restore` (review H2 of 2026-12-02: one subject, so that a rollback cannot start while the restore task works; the rollback and the cleanup are asked for only when the task is paused or finished, and the rollback ends the paused task first, see 29a). A subject shared with an
operation an administrator needs (a failover, `server/<id>`) is **never** used.

## 7. Settings

One document `backup.settings` (`PATCH /backup/settings`, `kingres_admin`; a change applies at the next decision unless stated); each part is adjustable
and a part that is switched off does nothing. Defaults are provisional and are the subject of the measurement step (section 27).

| Name | Type | Range | Default | Level | Applies | Restart |
|---|---|---|---|---|---|---|
| `enabled` | bool | | false | cluster | at once (R1) | no |
| `paused` | bool | | false | cluster | at once (R18) | no |
| `archive.compression` | enum | none, lz4, zstd, gzip | gzip (owner, 2026-12-01) | cluster | next segment | no |
| `archive.compressionLevel` | int | 1..19 | 3 | cluster | next segment | no |
| `archive.pushParallelism` | int | 1..8 | 2 | server | next segment | no |
| `archive.autoAbandonAtPercentOfWalDisk` | int | 0 (off), 50..95 | 0 (B-k) | server | at once | no |
| `archive.helperDeadlineSeconds` | int | 10..3600 | 120 | server | next file | no |
| `alerts.noVerifiedBackupDays` | int | 0 (off), 1..365 | 0 (off, B-i) | cluster | at once | no |
| `alerts.keySheetDays` | int | 7..365 | 90 | cluster | at once | no |
| `backup.fallbackToFull` | bool | | true for scheduled runs, false for a manual incremental (a request option) | cluster | next run | no |
| `repository.fullPercentFree` | int | 1..50 | 5 | repository | at once | no |
| `probe.megabytes` | int | 1..1024 | 64 | cluster | next probe | no |
| `verification.amcheckRelations` | int | 0..1000 | 20 | cluster | next verification | no |
| `restore.assumedReplayMegabytesPerSecond` | int | 1..10000 | 20 (provisional, a conservative figure until section 27 measures it) | server | next plan | no |
| `restore.scratchPerServer` | int | 1..4 | 1 | server | next start | no |
| `archive.timeoutSeconds` (`archive_timeout`) | int | 0, 30..3600 | 300 (B-m; 0 = off) | cluster | reload; rendered in the fixed block with the helper lines (9.1), shown as "managed by Backup" on the Configuration page | no |
| `archive.behindWarnSegments`, `behindCriticalSegments` | int | 1..10000 | 8, 64 | cluster | at once | no |
| `archive.behindWarnPercentOfWalDisk`, `behindCriticalPercentOfWalDisk` | int | 1..99 | 20, 40 | cluster | at once | no |
| `summaries.keepDays` (`wal_summary_keep_time`) | int | 1..90 | 14 | cluster | reload; rendered in the fixed block (9.1) | no |
| `summarizer.behindWarnSegments`, `summarizer.behindCriticalSegments` | int | 1..10000 | 8, 64 | cluster | at once | no |
| `backup.switchWalSeconds` | int | 5..600 | 30 | cluster | next backup | no |
| `backup.endSegmentDeadlineSeconds` | int | 60..86400 | 900 | cluster | next backup | no |
| `repository.hardFloorPercentFree` | int | 1..20 | 2 | repository | at once | no |
| `retention.keepVerifiedDays` | int | 1..365 | 30 | repository | next expire | no |
| `retention.abandonedBranchDays` | int | 1..365 | 14 | repository | next expire | no |
| `backup.source` | enum | standbyPreferred, primaryOnly, standbyOnly | standbyPreferred | cluster | next run | no |
| `backup.rateLimitMegabytesPerSecond` | int | 0 (none), 1..10000 | 50 per instance | server | next chunk | no |
| `backup.maxParallelGroups` | int | 1..16 | 1 | cluster | next run | no |
| `backup.checkpointFast` | bool | | false (a spread checkpoint) | cluster | next run | no |
| `backup.controlFiles.enabled` | bool | | true when encryption is on | cluster | next run | no |
| `restorePoints.waitForMovesSeconds` | int | 0..3600 | 300 | cluster | at once | no |
| `restorePoints.barrierBudgetSeconds` | int | 1..120 | 10 | cluster | at once | no |
| `barrier.capSecondsPerMinute` | int | 1..60 | 15 | cluster | at once (R-INT-3) | no |
| `retention.*` | see `backup_retention` | | 2 fulls, 14 days, 6 incrementals per full, the archive follows | repository | next expire | no |
| `verification.maxGigabytes` | int | 1..100000 | 0 (the free space decides) | server | next start | no |
| `restore.scratchMemoryMegabytes` | int | 128..65536 | 1024 | server | next start | no |
| `restore.scratchReservePercent` | int | 5..50 | 10 | server | next start | no |
| `restore.keepScratchOnFailure` | bool | | false | cluster | next start | no |

The frequencies (full, incremental, restore point) are **schedules** (`backup_schedule`, section 11.1), not settings; by the owner's decisions no schedule of restore points exists until an administrator adds one (B-f) and verification has no schedule at all (B-i); the
others are the subject of the measurement step (section 27). Per-server overrides exist for the rate, the parallelism, the scratch memory and the reserve (`PUT
/backup/servers/{serverId}/settings`); `null` removes one. Values are validated against each other (a critical level above the warning; a retention that
keeps at least one full).

## 8. Repositories

A repository is the place that holds the archive and the backups of **every lineage of the cluster** (section 6.1). The first version has two kinds, S3 and a
directory (B-c); "another PostgreSQL database" is analysed in 8.4 (B-d).

### 8.1 Identity and layout

- **The identity file.** At the root of every repository the feature writes `kingres-repository.json`: the format version, the **cluster id**
  (a random id made when the cluster was created or, for a cluster that has none, when backup is first switched on, kept in `backup_state` and in the
  control files), the time and the key id of the encryption (not the key). Before it writes anything else the setup reads the file: no file and an empty
  root is adopted; a file with this cluster's id is accepted; **any other content is refused** with `repository_belongs_to_another_cluster` (R5). Two
  clusters that share a bucket must use different prefixes; two clusters that share a prefix by mistake are stopped at the first write, not at the first
  restore.
- **The catalogue objects.** Beside every backup, every restore point and every new timeline the feature writes a small JSON object under
  `kingres/catalog/` (sealed when the repository is encrypted, named by time and kind): the label, kind and parent, the WAL range, the restore point's name
  and `nodes`, the topology of the cluster at that moment (groups, servers, databases with their extension lists, no secret). They are what a restore into an empty
  cluster reads (13.2) and what `backup.catalog.rebuild` rebuilds the rows of 6.1 from. They are written by the project's own repository client (8.6) in
  one object each, next to the tree of the engine.
- **The layout** is below `archive/`, `backup/` and `control/` (`archive/<group>-<system identifier>/<timeline>/<segment>.<ext>`,
  `backup/<group>-<system identifier>/<label>/...` with the manifest, the files and a `complete` marker written last).
  The root holds nothing else.
- **No overwriting.** A segment or a backup file that already exists with **different** content is an error (R4); the same content is a success (a repeated push
  after a lost answer). An S3 object is written whole (single PUT or multipart completed) and **published by a final small object** (`complete`), so a reader
  never sees a half backup; a directory repository publishes by `rename` after `fsync` of the file and of the directory.

### 8.2 The probe (R10)

`RepositoryProbe` is run when a repository is created, after any change of its settings or credentials, every day by the tick (it is cheap), and by a button.
For **each server that has or may have a primary** (every server of the cluster, since a failover moves primaries) the leader asks the server over the
internal API (section 19) to do, in this order, and records each step with its time and the first error:

1. reach the endpoint (S3: the egress guard of the anchoring, K16: only the configured `host:port` is dialled, redirects are not followed, a name that resolves to
   a loopback, link-local or multicast address is refused, and the same check is done **when the repository is saved**, as well as at each probe, and the client dials the address it checked,
   so that a rebinding of the name after the check changes nothing; the endpoint
   is named only by a `kingres_admin`);
2. write a marker object `probe/<server>-<nonce>` of 1 MiB (S3: PUT, single part; directory: file, `fsync`, `rename`), read it back and compare its digest, list
   the prefix and see it, delete it, and see that it is gone; for S3 additionally a **multipart** upload of two small parts is done and aborted or completed
   (the first backup would otherwise be the first to learn that the store lacks it);
3. read the identity file (8.1);
4. measure the sustained write and read throughput with a bounded transfer (default 64 MiB, a setting of the probe, at most 1 GiB), which becomes the
   estimate that the console shows for a backup's duration;
5. for a **directory**: the checks of 8.3;
6. for S3: that the key can **list**, **put**, **get** and **delete** and cannot (as far as the store says) create buckets or touch other prefixes is not
   checked (the policy is the administrator's), and the **retention of the bucket** (a lifecycle rule or Object Lock that would delete or freeze what the
   product writes) is read when the store allows it and shown as a warning: an Object Lock bucket cannot be used for WAL that is later expired by the
   product.

A repository is `ready` only when the probe has succeeded on every server. A server that cannot reach it makes the repository `unreachable` for that server,
the alert `backupRepositoryUnreachable` names the server, and a **backup refuses to start** while any server that holds a primary of a group in the run
cannot reach it; archiving on a server that cannot reach it is the alert of 9.4.

### 8.3 A directory (NFS, an attached disk, any mount)

A directory repository is a path **below `/var/lib/kingres`** (the only place the service may write, K5), by default `/var/lib/kingres/repositories/<name>`
for the administrator to mount a share on. This is the lesson of phase 20 (K31): the product mounts nothing, takes no capability and changes no unit; the
administrator mounts the disk or the share, as root, on the path **before** the repository is created, and the setup checks what is there:

1. the path exists, is a directory, is owned by or writable for the service user, and is **not a symbolic link** that leaves `/var/lib/kingres` (resolved with
   a check that every component stays below it, so the repository cannot be pointed at `/etc` through a link);
2. it is a **mount point** or the administrator confirms that it is a plain directory (the field `acknowledgePlainDirectory`): a repository on the same file
   system as the instances is **a copy beside the original, not a backup against the loss of the disk or the server**; the setup compares the file-system
   identity (`statfs` fsid and the device number) of the path with that of every instance directory and of the WAL directory of phase 20 and answers
   `repository_on_data_disk` (a warning that the console shows in red and that the administrator acknowledges) when they are the same. The path of a
   directory is **not** recognised by its device number alone (the lesson of phase 20, K31: a device number says nothing across a remount); the identity file
   (8.1) is what says "this is our repository";
3. the file-system type is read (`statfs`): **NFS** is accepted with the conditions below, **a local file system** (ext4, xfs, btrfs) is accepted, a
   file system that is known to lose renames or `fsync` (a `tmpfs` or an `overlay` of a container) is refused with the reason;
4. **it is the same share, mounted at the same path, on every server** (a failover moves a primary to another server and its archiver must write to the same
   repository): the probe of 8.2 has each server write a marker that every other server reads (server A writes, B reads, and the reverse), so a share that is
   mounted on some servers only, or two different local directories with the same name, is found at once (`repository_not_shared`);
5. **the user id**: the service user `kingres` is created by the package and may have a different numeric id on different servers; on NFS the share
   sees the numeric id. The probe has each server create a file and every other server open it for write; a mismatch is reported with the ids
   (`repository_owner_mismatch`) and the guide says what to do (the same id on every server, or an export that maps every client to one id). This is trial
   T21; **[Needs verification]** whether `root_squash` and `all_squash` setups behave as expected;
6. **NFS semantics**: a directory repository relies on `rename` being atomic, on `fsync` of file and directory being honoured and on `O_EXCL` creation being
   reliable for the marker objects. Reliable `O_EXCL` over NFS needs version 4 (or 3 with a lock manager); the check refuses NFS version 3 and `soft` mounts
   (`repository_nfs_unsafe`: a `soft` mount can return success for a write that was not stored), reading the options from `/proc/self/mountinfo` (readable under the
   unit's sandbox: **[Needs verification]**, T21);
7. **mount propagation**: the unit's mount namespace is private for the paths it protects (`ProtectSystem=strict`, `ReadWritePaths`, K5), and by default a mount
   made on the host **after** the service started is propagated into it as a slave mount. **[Needs verification]** (T21): that a share mounted after the start
   is visible and writable in the service's namespace; if not, the guide says to mount before the service starts or to restart the unit, which is the
   administrator's act (R2);
8. **free space and growth**: the free space is read at each probe and each backup; a repository that is `full` (under 5 percent free, a setting) is refused for
   new backups and raises the alert; the WAL archive is **not** refused (it is what the disk cannot be allowed to lose), so the archive can fill the last
   space: see B-k.

### 8.4 "Another PostgreSQL database as a target" (B-d)

A physical backup is a set of files of a data directory plus the WAL that completes them; it **cannot be stored in a database in a way that PostgreSQL can
restore from**. What can be meant, with what each can and cannot do:

| Meaning | What it is | What it can | What it cannot |
|---|---|---|---|
| (a) A **continuous logical copy** of a database or a table to a PostgreSQL on another server | the outgoing live transfer of phase 24 | a second, live, queryable copy; selected tables; across versions | it is **not a backup** in the sense of an earlier point (it follows every change, including a bad `DELETE`, unless paused), it carries no WAL, no incremental history, no restore point; the ledger tables are not carried by logical tools (K22) |
| (b) A **physical replica** in a PostgreSQL that is not part of the cluster (a standby of one group's primary, or a copy fed from the archive) | `pg_basebackup` plus streaming or restore from the archive | a hot copy of one group, for disaster recovery of that group | one group only, not a consistent cluster; it follows damage like any standby; the replica is a KingresDB-compatible instance, not "any PostgreSQL" (the extensions and the library list must match); it is outside this phase |
| (c) A **repository kept inside a PostgreSQL database** (large objects or `bytea` rows written by a repository driver) | a third repository kind | the target can be any reachable PostgreSQL | PostgreSQL is not an object store: large objects are limited and slow to delete, the WAL and the vacuum of the target carry every byte twice, a 16 MiB segment per object is fine and a 500 GiB backup is not, and **the backup of the backup** becomes the problem of the target; possible with the native engine, which is the engine; no tool restores from it without our driver |
| (d) A **restore target**: restoring a table or a database into another PostgreSQL | the scratch restore of section 15 plus a load into another server | what is asked in (a) for one point in time | needs a loader that reaches that server (credentials: the same sealed-file rules) |

**Decided** (B-d, 2026-11-30): (a) is the answer and phase 22 has **no** repository in a database. Another PostgreSQL gets a live copy through the transfer of phase 24. The restore of a table or database to another PostgreSQL (d) is a later addition to section 15 that reuses the phase 24 transfer for the load, and is not in the first version. The cost: a site that has a PostgreSQL and no storage must add a directory or an S3 store; the option (c), a repository driver for a PostgreSQL, is not built.

### 8.5 Credentials (R8)

**This phase uses the shared credential store** (sealed files on every server, a generation, synchronisation by the leader, one per-server key; the first phase that is built and needs it builds it, and this design describes only **what it stores in it**: the S3 access key and secret of each repository, and the key of an encrypted repository). What follows describes that content and the rules of its use.

- **At rest**: a sealed file per repository on **every server**, `<data-dir>/backup/repositories/<id>.cred`, mode 0600, in an envelope of the same kind as the anchor
  targets' (K16: magic line, AES-256-GCM, the authenticated data names the repository and the generation), sealed under a **per-server key** `<data-dir>/backup/backup.key`
  (32 random bytes, mode 0600, made at the first use, the way `transfer.key` is made, K17). The key is on the same disk as the file: the seal protects the
  credentials from a copy of the **file** (a backup of `/var/lib/kingres` taken by a tool that does not take the key, a log, a screen), **not** from a person
  or process that can read both as the service user. This is stated in the console and the guide, and it is the same bound as the anchoring's credentials in clear
  (K16); a stronger seal needs a passphrase that the unattended archiver cannot have.
- **Nothing in the system database**: the system database holds `cred_generation` and a fingerprint (a short hash of the secret under a per-repository salt, to show that two servers hold the
  same one) and **never** a secret or a sealed secret. A restored system database therefore cannot disclose them either.
- **Distribution by generation** (the code of `ledgeranchor/credsync.go`, K16): the administrator's `PUT /backup/repositories/{id}/credentials` is accepted over
  TLS by the leader, which seals and sends the file to every server over the internal mutual-TLS API (section 19) with the next generation; a server refuses to
  write a lower generation over a higher one (409 `older_generation`); the leader gives a file to a server with a lower generation; a server that has no file
  is shown as `credentialsMissing`. The secret exists in memory of the leader only for the call; the request and the answer never contain it (a body of
  `PUT .../credentials` is a write-only object).
- **Never shown again**: no operation returns a secret or a fingerprint of the key's content beyond the short, salted one; the console shows `set on 4 of 4
  servers, generation 3, last changed by <actor>`.
- **A server that joins** gets the files before its first archive command is rendered (the order of the start of a new instance's managed block: 9.1); **a server that is removed
  while it holds a file and cannot be reached** is treated as knowing the credentials (the guide says to rotate them), as the escrow of the certificate authority does (`docs/guide/operator-guide.md:161`).
- **The IAM role** or the instance metadata of a cloud host as a source of S3 keys is **not** supported in the first version (sigv4 does no credential discovery, K14);
  static keys with an optional session token are.
- **The key of the encrypted repository** is a different thing and is in section 17.

### 8.6 S3 specifics

- Path style and virtual-host style and a custom endpoint, as the anchoring (K15); region; a CA bundle for a store with a private authority (the anchoring has the
  same, K16); `https` is required unless the endpoint is on a loopback or the administrator ticks `acknowledgeInsecureTransport` (and then it is in the audit).
- Objects are written with a content digest sent in a header and compared with the store's answer; multipart parts of 8 MiB by default growing so that a
  file of the largest size stays below 10 000 parts; a failed part is retried with back-off; an upload that is not completed is aborted at the end of the
  task and by a sweep (`AbortMultipartUpload`) so that a failed backup leaves no cost behind.
- The store's **consistency and conditional writes** (`If-None-Match`) are not relied on: the identity file and the `complete` marker are enough
  (8.1). **[Needs verification]** (T4) per store (AWS S3, MinIO, Ceph RGW, Wasabi, Backblaze B2 in S3 mode): multipart, ranged reads, list pagination.
- The existing `worm` client is **not reused** (it holds the whole body in memory and has no list, delete or multipart, K15); `sigv4` **is** reused as it
  is (K14: the payload hash is the caller's, `UNSIGNED-PAYLOAD` over TLS or the hash of a part that is in memory, one part at a time). The client built on it is new code of the project (B-a): PutObject by parts (multipart and its abort), a ranged GetObject, a paginated list, DeleteObject, retries with back-off and the digest checks above, and
  no credential discovery (8.5).

### 8.7 Deadlines and hung mounts

Nothing of the feature may wait for a repository without a deadline. **S3**: every operation has a connect timeout and a total timeout (`archive.helperDeadlineSeconds`, default 120, per part for large objects). **Directory repositories**: every system call that touches the mount from **`kingresd`** (`statfs`, listing, the probe's reads and writes, the free-space reads of 8.3) runs in a **child process or a bounded worker with a deadline**, and a repository that does not answer in time is marked `unreachable`, so that a hung mount never holds a thread of the control plane. **The helper** has the same deadline for each file, after which it exits above 125 on a fetch and 1 on a push (a push is retried by PostgreSQL). **A residual risk is stated**: a `hard` NFS mount whose server does not answer leaves the helper in uninterruptible I/O that no deadline of ours can interrupt, so PostgreSQL's archiver waits and a shutdown or `config.restart` of that instance can hang until the unit's `TimeoutStopSec` ends in `SIGKILL`; the alert `archiveStuck` (9.4) names it, and the guide says to mount with `hard,intr`-equivalent options that the file-system type supports and to prefer S3 where that matters.

## 9. WAL archiving and the one restart

### 9.1 How archiving is configured while the four parameters stay refused

The Configuration page keeps refusing `archive_mode`, `archive_command`, `archive_library` and `restore_command` (K1) and `RenderManaged` keeps rejecting them from
`Extra` (K2): **nothing in the existing refusal changes**, and a user cannot set them by any existing way. The feature writes them through a
**typed, separate field** of the settings that render the managed file, `ManagedSettings.Backup`:

```
type BackupBlock struct {
    Instance    int      // the instance directory id: the helper reads its state file by this id
    Helper      string   // a fixed absolute path under the product prefix, validated against the package layout
    ArchiveMode string   // "always" (B-l, section 9.2) while on, "hold" states are in the state file; absent otherwise
    Timeout     int      // archive_timeout, from backup.settings (archive.timeoutSeconds): rendered with the block and removed with it
    KeepDays    int      // wal_summary_keep_time, from backup.settings (summaries.keepDays)
    Summarize   bool     // true only for the instance whose role file says primary (9.1a); false for every other
}
```

rendered **after** the include of the override file, in the fixed block (K2: a fixed block beats an override), as:

```
archive_mode = 'always'            (every instance of the group, 9.2, B-l)
archive_command = '/opt/kingres/bin/kingres-backup push --instance <id> %p'
archive_timeout = '300s'          (archive.timeoutSeconds, B-m)
summarize_wal = 'on'              (ONLY in the instance whose role is primary; 'off' in every other, 9.1a)
wal_summary_keep_time = '14d'     (summaries.keepDays)
```

**Who writes and who removes the timing lines.** `archive_timeout` and `wal_summary_keep_time` are `sighup` settings and are **rendered in the fixed block with the other lines**, from the one source of truth `backup.settings`; the Configuration page shows them as "managed by Backup" and refuses a change (a fixed block beats an override, K2, so an override could not act anyway). They are removed with the block, and at a switch-off the reload of 9.6 sets them to their neutral values at once (`archive_timeout = 0`, `summarize_wal = off`), so that nothing keeps forcing a 16 MiB segment every five minutes while only `archive_mode` waits for its restart (R1).

There is **no text of a user** in these lines: the helper path is a constant of the package, the id is an integer, `%p` is PostgreSQL's own. The restore
command is **not** written to a running instance at all: it is given only to an instance that a restore creates,
(section 13 and 15), where the helper is given **as a start option** of the restored instance (13.2 step 6), `restore_command = '/opt/kingres/bin/kingres-backup fetch --restore <id> %f %p'`. That is also why the
refusal of `restore_command` on the page can stay exactly as it is.

The managed block exists **only while the switch is on and the instance's server has the helper and the credentials** (9.2). It is part of the managed file
that every start of the instance reads (K2), so a new standby, a rebuilt old primary and a restarted instance all carry it: the state of archiving is a
property of the instance's file, not of a one-time action. Removing the block is the switch-off (9.6).

An **access rule** is added to the fixed rules of `pg_hba.conf` for the backup connection: `local replication kingresd
scram-sha-256` (K3: today no rule matches a replication connection of the service role; K4: the service role has the privilege), placed with the service
role's other fixed lines and kept by a planned switchover's hold rules because they keep `local` lines (K3). It is a **reload** of `pg_hba.conf` of each instance, listed in the dialog of R2.
(**[Needs verification]** T14: that the service role opens the replication connection with this line, on both majors.)

### 9.1a Where the WAL summarizer runs: a failover never waits for it (R21)

**The fact** (P18): at the end of recovery, that is at every promotion (a failover, a switchover, and step 9 of a restore), an instance that has `summarize_wal = on`, archiving active and a last segment without a status file (the normal case of an `always` standby that was streaming) calls `WaitForWalSummarization` and **waits until the summarizer has absorbed that WAL**; it gives up with an ERROR, which fails the promotion, only when the summarizer absorbed nothing for a minute. A summarizer that lags (a write burst, a restart) delays the failover by its backlog, and one that is stuck fails it. That is a way for this feature to hold up a failover, which the owner's standing conditions forbid.

**The design.** `summarize_wal` is **on only in the instance that is the primary of its group** (`ManagedSettings.Backup.Summarize`, rendered from the role file, K6) and **off in every other instance**. The test of P18 is made on the promoted instance's own setting, so a promoted standby **never waits**. After a promotion the new primary has the summarizer off until the monitor reloads it on (the monitor of 9.4 reads the role file and the setting of every instance in each pass, and reloads the instance whose role and setting disagree; a reload of `summarize_wal` is a signal, not a restart). A demoted primary is restarted or rebuilt as a standby and is rendered with the setting off. The monitor alerts `summarizerOnStandby` (warning) for an instance that is not a primary and has it on, and reloads it off. A restored instance is started with it off and has it turned on in step 12 (13.2); a scratch instance has it off.

**What it costs, stated plainly.**
1. **The first backup of a group after any failover or switchover is a full backup**, not an incremental: the new primary has no summaries for the interval since its parent backup (**[Needs verification]** T6 and T22: whether the summarizer, once on, starts from the oldest WAL still in the instance's `pg_wal` and so covers part of the gap; if it does, the planner still takes a full backup unless the summaries are proven to cover the interval from the parent's start, which 10.2 checks). A late or missing summary is never a held promotion: an incremental that finds it missing **fails loudly** and the task falls back to a full backup (`fallbackToFull`).
2. **Incremental backups are taken from the primary only**; a **full** backup is taken from a standby by preference (10.1). The primary pays the summarizer's reading of WAL it has just written and the incremental's reading of the changed blocks; the standby no longer summarizes.
3. Backups of a group that fails over often are mostly full; the console shows the reason ("the primary changed").

**Test.** `TestFailoverNotHeldBySummarizer`: a failover under a heavy write load with the summarizer on at the primary, on both majors; the time from the promotion request to the first write on the new primary is within the baseline's noise; and the negative test (a standby that has it on, after the monitor was stopped) shows the wait, which proves the test can see it. Section 27 measures the promotion time with and without it.

### 9.2 The helper, its state file and what it does

`kingres-backup push --instance <id> <path>`: it reads `<data-dir>/backup/instances/<id>.json` (written by `kingresd` with a rename: the repository
reference, the lineage, the compression, the encryption key id, the state `active`, `hold` or `off`), reads the sealed credentials, and:

- **The file name is the one input.** `%f` is validated against the fixed forms (24 hexadecimal digits, with `.partial`, or `<8 hex>.history`, or a segment name followed by `.<8 hex>.backup`), and any `/`, `..` or other form is refused before a repository key is built. `.partial`, `.history` and `.backup` files are **pushed and fetched like segments** (PostgreSQL needs them: a `.partial` is archived at promotion and never requested; a `.history` is requested at every timeline switch); "skip" means only that a fetch of a name that is not there answers "does not exist".
- state `hold`: this is the state of a restored instance until its restore releases it (13.2). With `archive_mode = always` **every file that recovery restores gets `.ready`** and is not recycled until it is archived (P20), so a helper that exited 1 for everything would leave all the WAL replayed since the backup in `pg_wal` for the whole restore. In `hold` the helper therefore **verifies and drains** a name that is **already in the repository with the same plaintext digest** (a segment or file of a timeline at or below the restore's branch point, which the restore fetched from there): it checks the existence and the digest and **exits 0**, so the restored segments leave `pg_wal` at their normal pace; for **every other name** (anything of the new timeline, its `.history` and `.partial`, and a name of an old timeline that is not in the repository) it **exits 1 without reading the segment**, PostgreSQL keeps it `.ready` and retries, and nothing of the new timeline is pushed before the lineage is ready for it;
- state `off`: exits 0 **only for a segment that the administrator has abandoned** (9.5), counting every segment it drops in the state file and logging the last 64 names, so that an `off` set by mistake shows as a growing counter in the alert; a missing state file is an **error** (exit 1), because a segment that PostgreSQL believes archived is gone for ever (R4);
- otherwise pushes the segment (compress, seal, upload with explicit connect and total timeouts, confirm), and exits 0 only after the confirmation.

`kingres-backup fetch` (the `restore_command`, given only as a start option of a restore, 13.2 step 6, never written to a file, 9.1) has this **exit-code contract** (P14):

| Exit | Means | When |
|---|---|---|
| 0 | the file was fetched, decrypted and its checksum matched | |
| 1 | the repository **answered authoritatively that the object does not exist** | a 404 or an empty listing of a store that answered a healthy probe in the same call; a file absent on a mount that answered `statfs` |
| 126 or more, or a signal | **everything else** | a network error, a 5xx, a refused key, a decryption or checksum failure, a short read, a timeout, a missing state file, a credential that cannot be read |

PostgreSQL treats 126 and above as FATAL, so a failure of the repository stops the recovery loudly; only a real "does not exist" lets recovery go on. **No restore is ever run to "the end of whatever is there"**: it has an explicit end (a restore point; for a restore to the end of the archive, the planner finds, with the engine's own reader over the last segments of the archive (`pg_waldump` of the same tree), **the start LSN of the last record that lies completely inside the archive**, and sets `recovery_target_lsn` to it with **`recovery_target_inclusive = on`** and the action `pause`: recovery then applies that record and stops (P19). A target at the end of the last segment, or with `inclusive = off`, would never be reached, because the next record is in a segment that is not there, and every such restore would end in the FATAL below), so that a fetch that returns "does not exist" too early is the FATAL "recovery ended before configured recovery target was reached". **[Needs verification]** T26: with a store that drops connections at random, every restore either reaches the end or fails, never promotes short.

It runs in the archiver of the instance, in the unit's sandbox (K5); its log is one line per segment in `<data-dir>/backup/log/<id>.log` with a rotation, never a secret and never the path of the data directory's contents. One process per segment: **the cost of an idle cluster is one process start per `archive_timeout` period or per 16 MiB of WAL**; `archive_timeout` defaults to 300 s while the feature is on (0 = off) and the **recovery point objective** that follows is B-m.

**Mode `always` on every instance of a group, not `on`** (B-l, decided; P11, verified): with `on` a standby marks every segment it receives as done and never archives it; after a failover the segments that the old primary completed but had not archived (the whole backlog during an archive outage) would be held only by the new primary, marked done, deletable, **never archived**: a hole that no scan of the helper can close (the first push happens at the first segment of the new timeline, and the files may already be recycled). With `always` the standby notifies each received segment, the helper pushes it, and **the old primary and the standby may push the same segment**: the helper accepts the same content under a known name and refuses a different one (R4), so a double push is harmless. **The cost, stated plainly**: every standby uploads its group's whole WAL as well (twice the upload and twice the requests for a group with one standby), keeps its own backlog during an outage and needs the same credentials and the same restart; a group with two standbys uploads three times. **There is no `on` mode and no setting for it**, and therefore no hole check after a promotion: the cheaper mode, with a check at every promotion that marks the chain broken and starts a full backup when a hole is proven, was offered and not chosen. A hole that is nevertheless there (a repository that lost an object) is found by the planner of a restore (`archive_gap`, 13.1) and by level 1 of a verification (12), never silently. The backup of a standby (10.1) also needs `always` to wait for the end segment (P16).

**"The same content" is defined, for every repository** (R4, the double push of `always`): the helper stores, as metadata of each object bound into its authenticated data, the **SHA-256 of the plaintext** (a fresh encryption of the same segment differs byte for byte, and with `public-key` the helper cannot decrypt to compare); "the same content under a known name" means the same plaintext digest. The check is a read of the metadata before the write and has **no conditional write** behind it (8.6: `If-None-Match` is not relied on), so two pushers of **different** content under one name can still overwrite each other in the window between the check and the write; the window is stated, the two pushers are the primary and a standby of one group whose copies of a streamed segment are expected to be byte-identical (T3 compares the bytes), and a mismatch is found by the verification of 12 and the planner of 13.1, never silently.

### 9.3 The one restart (R2, B-h)

`archive_mode` is `PGC_POSTMASTER` (P1): an instance takes it only at a restart. No way around it exists in this tree: `archive_mode` has no alternative that a
reload can carry, `archive_library` and `archive_command` do not start archiving while the mode is off, and `pg_receivewal` (streaming the WAL
instead of archiving) is **rejected** here for three reasons: it needs a replication slot on the **primary**, which does not move with a failover (a slot is
not in a base backup, P9, and not copied to a standby), so every failover would leave a gap; it holds WAL on the primary without bound when the receiver is down
(the same disk risk as a failing archive, without the helper's confirmation); and it is another long-running process per group that the feature would have to
supervise on whichever server is the primary now.

So switching archiving on is **two things**, and the second is never done by the feature:

1. **Stage** (the task `backup.enable`, no restart): per instance, write the managed block (9.1) and the state file, reload the instance (the reload applies
   `archive_command`, `summarize_wal` and the access rule; `archive_mode` shows as **pending restart**, K26), and record per instance `restartPending: true`.
   Archiving is not working yet, and the console says so on the Backup page and the Servers page (`archiveState: waitingForRestart`). A backup is not offered
   for a group until every instance of it that will become a primary has restarted (below).
2. **Restart, offered**: the Backup page shows a card "Archiving needs a restart of N instances" with the downtime of each (**a primary that restarts is downtime for
   its group**, K26), the order, and a button that **starts `config.restart`** (`restartPendingInstances`, `acknowledgeDowntime: true`, `kingres_admin`, one
   server at a time, standbys before primaries unless the pairs of values say otherwise, stops at the first failure: all K26) restricted to the instances that wait for
   the archive restart; an administrator may instead restart each instance with `restartThisServerInstance` or do it in the next planned window, **or switch
   backup off again** (9.6). Nothing starts it automatically; the card has no timer. **A restart takes every staged change of the instance, not only this one** (phase 20's staged memory, phase 16's managed key file, a library list): the card and the typed confirmation of the restart **list every staged change that the restart will take** (read from `pending_restart` and from the staged files of the other phases), not only the archive's.

The order matters for the standbys: a standby restarted first picks up `archive_mode = always` and is ready to archive when promoted; a primary restarted last
has the downtime. For the **map group**, whose primary holds the system database that the task engine uses, the restart follows the existing refusal and order of `config.restart` (K26).

**Instances created after the switch** (a new server, a new standby, a rebuilt old primary) are created with the block in their managed file from the first start; they never need
the restart. **There is no option that prepares a cluster in advance** (B-h, decided): such an option would run the helper at every WAL segment while backup is off, an exception to R1 ("off means nothing"). An existing cluster needs one planned restart window, and so does a cluster that is created now and switched on later; the restart is offered and taken by an administrator, as above.

### 9.4 Monitoring the archive

A monitor pass (a tick of the existing monitor, not a new loop) reads, per instance, `pg_stat_archiver` (`last_archived_wal`, `last_archived_time`, `last_failed_wal`, `last_failed_time`, `failed_count`) through a safe session, the count of `.ready` files under `pg_wal/archive_status` (by name, not by content), and the free
space of **the file system that holds `pg_wal`** (a symbolic link to a phase 20 WAL directory is followed, so the percentages are those of the volume that would fill, K31); it compares with `archive.behind*` (7) and raises `archiveBehind` (warning), `archiveBehindCritical` (critical), `archiveFailing` (a failed count that grows), `archiveWalDiskLow`, and `archiveStuck` (a helper process older than `archive.helperDeadlineSeconds`, the residual risk of a hung `hard` NFS mount, 8.7).

**The summarizer** (P21, R21): the same pass reads `pg_get_wal_summarizer_state()` of each primary through the safe session, compares the summarized position with the flush position, and raises `summarizerBehind` (warning) and `summarizerBehindCritical` (critical) at `summarizer.behindWarnSegments` and `behindCriticalSegments`, because **WAL is not removed until it has been summarized** (P21): a summarizer that lags or is stuck fills `pg_wal` with no relation to the archive, outside what `pg_stat_archiver` and the `.ready` count can see. It also checks that every instance that is not a primary has the summarizer off (9.1a) and reloads it off with the alert `summarizerOnStandby`.
The alert text names the first failure of the helper's log (redacted) and the server. **The alerts are raised by the leader; a server also raises its own local alarm** (a line in the journal of `kingresd` and a file `<data-dir>/backup/alarm.json` that `kingres-cli backup status --local` prints) at the critical level, so that the alarm exists when the leader cannot record it. The monitor never changes the archive by itself.

### 9.4a The WAL device of phase 20 (the archive backlog is an input to its size)

When a server's `pg_wal` is a link into phase 20's **one shared WAL root**, **one repository outage fills it for every instance at once**: with `always` (B-l) every instance, primaries and standbys of other groups alike, keeps its whole WAL, and a standby's backlog fills the device that the primary of another group writes to. Three rules, each with its test:
1. **The allowance.** Phase 20's size check takes an input "WAL allowance of other features"; this phase fills it with `archive.walAllowanceSegments` (default 64 segments, 1 GiB) **per instance on the server** (`always` makes every instance count) and reports it through the server's info; `backup.enable` and the configuration push **refuse** (409 `wal_device_too_small`, naming the server, the device, the need and the free size) when the allowance does not fit. **What this design relies on from phase 20:** the size formula takes that input and shows it on its page.
2. **A level is chosen.** On a server whose WAL is on the shared device, switching backup on **requires a choice**: set `archive.autoAbandonAtPercentOfWalDisk` (50 to 95) **or** type an acknowledgement that a repository outage can fill the shared device and stop the primaries on it. The default of B-k (the automatic exit off) is not changed; the choice is a gate, not a default (decided, R-P22-3: the choice is **required**, and the default of the automatic exit stays off). `enableBackup` carries it per server (`walDevicePolicy: [{serverId, autoAbandonPercent | acknowledgeSharedDevice: true}]`), and without it the answer is 409 `wal_device_choice_required` naming the servers; the switch-on dialog shows one line per such server. The percentages of 9.4 are measured on the device that holds `pg_wal`.
3. **One alert for one root cause.** A full WAL device is the alert `diskSpaceLow` (purpose `wal`) of phase 20; this phase raises `archiveWalDiskLow` **only when the `.ready` count explains the growth** and names the parent, so that the console groups them.
Test: `TestWalDeviceAllowance` (an instance count that does not fit is refused; a repository outage on a shared device with the level set ends in the local abandon before the device is full).

### 9.5 The exits: local abandon and the optional automatic abandon (R4, B-k)

A full `pg_wal` stops the primary (PostgreSQL PANICs when it cannot extend the WAL), so an archive that cannot be drained is **a threat to the database the feature was switched on to protect**, and the way out must **work when the control plane cannot reach its own database**, which is exactly the case when the map group's primary (it holds the system database and the busiest group's WAL) is the instance that fills. Three exits, in the order of use:

1. **Repair the repository** (credentials, a full bucket, a network): the backlog drains by itself.
2. **Local abandon**, with no system database: `kingres-cli backup archive abandon --local --instance <id>` (also `kingresd -abandon-archive <id>` as the same code, for a host where only the binary runs) on the **server of the instance**, a typed confirmation (the instance id and the word `abandon`) and a reason, run as the service user (the file is the service's): it writes the instance's state file `off`, sets **`summarize_wal = off`** in the same reload (so that the summarizer cannot hold WAL back either), **reloads that instance directly over its private socket** (no REST, no task, no system database: the instance's own `pg_ctl reload`), appends a record to a journal on disk (`<data-dir>/backup/abandoned.json`), and returns. PostgreSQL then recycles the held segments at the next checkpoint (the helper exits 0 for them and counts them). When the control plane is back it **reads the journal** (a leader step of the monitor) and marks the lineage `chain_broken`, raises `archiveAbandoned` (critical), audits the act with the actor and reason from the journal, and requires a new full backup. **The bound**: the act needs a person with a shell as the service user on that server (or root), and the data of the segments dropped is not in the archive (the chain is broken, the backups of the lineage are restorable to their own end only).
2a. **Summaries off, with no system database** (the exit for a lagging or stuck summarizer, which fills `pg_wal` while the archive is healthy, P21): `kingres-cli backup summaries off --local --instance <id>` (the same code, typed confirmation, run as the service user) sets `summarize_wal = off` in that instance by a reload and records it in the journal; PostgreSQL then removes the WAL that was waiting for the summarizer at the next checkpoint. **Its price** is recorded in the journal and read by the control plane like an abandon: **the incremental chain is broken** (the next backup of the group is a full one), and the archive is untouched.
3. **The administrator's remote abandon** `backup.archive.abandon` (REST, `kingres_admin`, typed): the same effect through the task engine, for the case when the control plane is healthy; it calls the local exit on each server of the group.

**The automatic exit, off by default** (`archive.autoAbandonAtPercentOfWalDisk`, 0 = off, 50..95; an administrator who sets it **types an acknowledgement that a chain break will happen by itself**, audited): when the file system of `pg_wal` reaches that level and the backlog is not shrinking, **the monitor on that server itself** (a loop of `kingresd` that reads only local state, so it needs no system database and no leader) first turns the summarizer off when it is the one that holds the WAL back, and otherwise performs the local abandon, and raises the critical alert `archiveAbandoned` (or `summarizerStopped`) that says the chain is broken and which segments were dropped, and the next full backup is started as soon as the repository answers. The level must be above the critical alert's (validated). It trades a **silent-by-policy chain break** for a **primary that keeps running**, and the owner chose to offer it (B-k): off by default, enabled only with a typed acknowledgement. **Whatever the choice, no exit ever drops WAL without a record that says so.**

Every backup of an abandoned lineage is "restorable to its own end only"; the console says so and requires a new full backup after the repository is repaired or replaced.

**Two bounds of `always`** (stated, not hidden): a standby that is cut off from the repository fills **its own** `pg_wal` too (its restartpoints cannot recycle `.ready` segments, P20), and can crash, so the redundancy that the backup was to complement is lost; its exit is the same local abandon on that instance. And the local abandon of **one** instance marks the **whole lineage** `chain_broken` by policy, although the other instance of the group may still be pushing the same segments: that is the safe reading (a lineage returns to `archiving` after the next full backup, and the planner of a restore still proves the archive segment by segment, `archive_gap`).

### 9.6 Switching off

`backup.enabled = false` (a PATCH, `kingres_admin`, a confirmation): running tasks are cancelled at their next safe point; the state files are set to `off`
(so the helper, if PostgreSQL still calls it, exits 0 without reading the segment, because a switch-off is recorded as an abandon of every lineage (9.5: the same counter and the same record): the administrator has switched the archive off knowingly, which is a
**break of every lineage's chain**, shown in the confirmation); the managed blocks are removed at the next start of each instance (a start for any reason) or by
the offered `config.restart`; `archive_mode` stays `always` until then with the helper doing nothing (**the residue: one process start per segment, shown on the page
as "archiving residue, removed at the next restart"**, a stated bound of R1); no repository is touched; **the repositories and their content stay** (deleting them is a
separate, typed act on a repository). Switching it on again adopts the repository by its identity file and requires a new full backup because the chain was broken. **Switch-off and switch-on in the same restart window:** until a restart removes the block, `archive_mode` is still `always` and a switch-on needs **no** restart (the block is rendered again and reloaded); after a restart has removed it, `archive_mode` is off again and the next switch-on needs another offered restart (9.3).

## 10. Backups

### 10.1 What is backed up and from where

The unit of a backup is **one instance, one group**: a backup run is a set of per-group backups plus the restore point of 11.2 that relates them. For each
group the source is:

- `standbyPreferred` (default): a **full** backup is taken from a **ready standby** of the group (state of the standby registry), preferring the one on the least loaded server, and from the primary only when there is none; the label records which. The backup from a standby does not touch the primary's I/O. An **incremental** backup is taken **from the primary only** (9.1a: the summarizer runs only there), so P5 (an incremental backup of a standby can fail for lack of a restartpoint) does not arise;
- the instance is chosen **at the start of the group's step and checked again at its end** (the role file, K6): a failover during the backup ends that group's backup
  `failed` with `instance_role_changed` when the source was the primary that was demoted, and **is not a failure** when the source was a standby that stays a standby
  (its replay continues).

The connection is a replication connection on the instance's private socket (`pg_basebackup` with the access rule of 9.1; the task runs it as a
child of `kingresd`, with its output read for progress). **A backup does not use the system database's backup role or a client role**: it uses the service role.

**Source rules (the standby and the end segment).**

- **The end segment is waited for, and the wait is forced from outside** (P22). `pg_basebackup -X none` does not send `NOWAIT`, so after the files are copied the server waits **without an upper bound** until the last WAL segment and the backup history file are archived: on a primary when archiving is active, on a standby only with `always`, and a standby cannot switch WAL. The task therefore **watches the child** (the progress shows when the file phase is over); from then on it calls **`pg_switch_wal()` on the primary of the group every `backup.switchWalSeconds`** (default 30) until the end segment is in the repository, and **kills the child at `backup.endSegmentDeadlineSeconds`** (default 900; a standby does the same wait for the segment that the primary's switch produces and the standby then streams and archives, `always`). A backup whose end segment does not arrive by the deadline is `failed` with `wal_missing`, never left waiting. The same deadline holds for a backup from a primary when the archive is down (the infinite wait of P22 exists there too).
- **The source of an incremental is the primary, and a change of primary is a full backup.** WAL summaries are kept **per instance** and are not in a base backup (the contents of `pg_wal` are excluded), so an incremental backup needs the summaries of the instance that takes it from the parent's start LSN (P3), and by 9.1a only the primary has any. An incremental is therefore taken from the **same instance that took its parent** only when that instance is still the primary of the group and its summaries cover the interval (the monitor records the first LSN covered by each primary's summaries); after a failover, a switchover or a rebuilt instance the run takes a **full** backup and says why. A failed incremental is **not** retried from a standby: it falls back to a full backup (`fallbackToFull`), taken from the standby by preference.

### 10.2 Full and incremental

- A **full** backup: `pg_basebackup` in **tar format on its standard output** (`-Ft -D -`, which PostgreSQL allows only with one tablespace: KingresDB creates none, 13.6, and a backup with another tablespace is refused), with `--manifest-checksums=SHA256`, `--checkpoint=spread` (or `fast` by the setting) and `-X none`. The task reads the tar stream, **uploads every member as an object of its own** (the files of the data directory; the manifest, which `pg_basebackup` appends as the last member, is uploaded last) with the rate limit (7) and a progress record, and writes the `complete` marker **after** the manifest object and after the end segment of the WAL range is in the repository. **There is no resume**: a stream that breaks restarts the whole backup (the objects of the failed attempt are removed by the sweep); "resume" in section 3.1 means the retry of one **part** of one object, not of the stream. The repository stores **files, not tar**, so that `pg_combinebackup` (P7: it reads directories) can be given a downloaded directory. **[Needs verification]** T25: the tar stream uploaded member by member against a large data directory, memory use, the order of members, and the manifest as last member (`pg_basebackup.c`), on both majors.
  The backup is `complete` only when the manifest's `WAL-Ranges` (P8) end segment is **in the repository** (the server waits for it and the task forces and bounds that wait, with the switch and the deadline of the source rules above, P22); a backup whose end segment never arrives is `failed` with `wal_missing`, not complete. This is the item that makes "a backup is good" a statement about the repository and not about the source.
- An **incremental** backup: `pg_basebackup --incremental=<manifest of the parent>` (P3), with the parent manifest read from the repository (the catalogue); the parent is the
  **latest complete backup of the same lineage on the same timeline or an earlier timeline that the server did not leave before the parent's WAL ended** (P3's
  condition, checked from the history files before the call so that a failure is explained, not just reported). When `summarize_wal` has been off for part of the interval, or the
  summaries are removed (P2: `summaries.keepDays` default 14 against PostgreSQL's 10), the call fails: the task **falls back to a full backup only on the
  administrator's setting `fallbackToFull`** (default on for scheduled runs, off for a manual incremental); the fallback is recorded.
- The chain is stored by `parent_label` (6.1): P6 says PostgreSQL does not know it, so **the repository does**; an incremental that names a parent that is not in the repository
  is not `complete`.
- Files that PostgreSQL sends whole in an incremental (P4: the free-space map, non-relation files, files created since the parent) are the reason an incremental of a write-heavy
  database is not small; the console shows the stored size and the ratio, not a promise.

### 10.3 The map group and the system database

The map group is a group like the others; its instance holds the system database `kingres_cp` (and the other databases of that group). Nothing is special in the backup; what is
special is the **restore** (13.4) and the **task**: a backup task of the map group runs on the leader, whose lease and records live in the very instance that is being
copied, which is fine (a read-only copy, no stop). The system database of the control plane is the thing a disaster recovery restores first.

### 10.4 Columnar, ledger and extension state

Columnar relations are in ordinary relation files with block references in their WAL (K28), so the incremental logic applies (T17 confirms by restoring a chain of a columnar table and
comparing); a table of the ledger is an ordinary heap and the chain of its blocks is in the database (K22: physical backups carry it); logical replication slots are not in a backup (P9): after a
restore the bucket moves that were in progress are resolved by `resume_bucket_moves()` (13.5).

### 10.5 The files of kingresd and what is not backed up

`backup.controlFiles` (a task step per server, `backup.run` step `Control files on server <id>`): a **sealed tar** of a fixed list below the data directory, written to the repository under
`control/<server>/<time>`: `pki/` (the certificate authority key **only if** the repository is encrypted and the administrator ticks `includeCertificateAuthorityKey`: a repository that is not encrypted
never holds the key), `ledger/keys/` (the signing keys that are already sealed by their own passphrase; **never** the passphrase file, K25), `failover/` journal, the sealed credential files **not at all**
(a restore into an empty cluster asks for the repository credentials again, 13.2), `transfer.key` and `backup.key` **not** (per-server and temporary), the **instance role and marker
files** (`kingres-role.json`, `kingresd-instance.json`, K6) and the generated `pg_hba` rules **not** (they are generated). `/etc/kingres/kingresd.json` and `kingresd.env` are outside `/var/lib/kingres`, so **not read** by the service: the report
lists them as "not included: back them up with your configuration management", as the operator guide says (K25). The report of every run lists what was included, what was left out and why.

### 10.6 Limits and interference

- **Rate**: `backup.rateLimitMegabytesPerSecond` per instance (7), applied by the task as it reads the stream; `maxParallelGroups` default 1: groups are backed up one after the other so that a cluster with
  many groups never saturates the network or the repository.
- **Nothing is held**: a backup takes no lock on user tables; `pg_basebackup` runs a checkpoint (spread) and holds back no WAL beyond the archive's;
  the extra I/O is the read of the files and, on a primary, the checkpoint.
- **Disk on the source**: a base backup of a standby needs no extra space on it; a backup retains WAL on the source only while it runs, bounded by the archive's confirmation.
- **A bucket move or a rebalance** does not stop a backup (the backup of one instance is consistent in itself); it only affects the **restore point** (11.2).

## 11. Restore points, schedules, retention

### 11.1 Schedules

`backup_schedule` rows (kinds `full`, `incremental`, `restorePoint`, `expire`; there is no schedule of verification, B-i) are created, edited, enabled and deleted in the console and the CLI. One scheduler **tick** (K13: `Every` is fixed at `Add`, so a
job with a period per schedule is impossible) runs every minute on the leader, reads the switch, and for each enabled schedule whose `next_run_at` is due **submits the task and runs it in a
goroutine** (`SubmitHeld` then the returned function, K9, so that the poll loop cannot take it); a task that cannot start (excluded, KX-P22-A) is skipped with a recorded reason and the schedule is tried at its next time (a schedule never queues a
backlog: a run that was missed by an hour is one run, not sixty). The cron expression has a time zone (default UTC) and a validated minimum interval (restore points: 5 minutes).

**A task claimed by the poll loop after a change of the leader** (K9) would run inside the loop and hold every other task: each long task of this phase therefore **begins with a check** (a value that the starter puts in the context of its
`RunNow`, absent when the poll loop runs it); when it is absent the task **pauses itself** (`task.Pause("taken_over")`) and the leader's tick resumes it with `Resume` and `RunNow` in a goroutine (the pattern of
`ops/dbimport_service.go:1909-1922`, K9), so a change of the leader costs a short pause and never a held loop. `SubmitHeld` is for starts; there is no such method for a resume, and the window between the commit of a resume and the claim by the goroutine
is covered by the same check (a poll-loop run pauses itself again and is resumed again, which is bounded by the tick's period).

### 11.2 The coordinated restore point (K18)

Task `backup.restorepoint` (subject `cluster/backup-restorepoint`), on a schedule and on demand, from a standby-independent session on the **map group primary** (a safe session, K29's rule on the search path):

1. **Preconditions** (a bounded wait, never a hold): no failover, rebalance, bucket split or schema move unfinished (the exclusion, KX-P22-A); every bucket move is outside the phase `switching` (read from `kingres.bucket_move_status`: a restore point **waits** up
   to `restorePoints.waitForMovesSeconds` for a move to leave its switch and otherwise ends `skipped` with `moves_switching`, to be tried at the next time; a rebalance that moves buckets all the time is a reason to take the point between two moves, not a
   reason to stop the move); all groups' primaries answer and every instance's `wal_level` is not `minimal` (the extension refuses, K18).
2. `SELECT * FROM kingres.create_restore_point($name)` with `statement_timeout = restorePoints.barrierBudgetSeconds` and `lock_timeout` small. **The barrier holds back distributed commits for its duration** (K18: a transaction about to prepare its remote writers
   waits there), which is the only way this feature touches user writes; the budget caps it (default 10 s, against the extension's own bound of `2 x node_timeout + 10` seconds), and a timeout falls into step 3. **The barrier falls with its caller** (K18), so a task that dies
   leaves nothing raised. **The barrier is cluster-wide and exclusive in intent:** four callers use it in the two releases (phase 19 step 3, this phase's points around every run and its optional schedule, phase 23's barrier cut, phase 24's cutover) under different task subjects that the unique-subject index does not serialise; whether two simultaneous callers are serialised in the extension (the `generation` of `kingres.internal_restore_barrier` suggests a guard, `contrib/kingres_shard/src/ha.c:876-898`) is **[Needs verification]**. This phase serialises **its own** callers (subject `cluster/backup-restorepoint`, and the inline points of a run wait for it), a second caller of another phase waits at the gate of 11.2a (one lock and a cap per minute), and the tests `TestTwoBarrierCallers` and `TestBarrierGateCap` run on both majors.
3. A timeout or an error: nothing is recorded as a point; the task records `failed` with the node that did not answer, and the next tick tries again; three failures in a row raise `restorePointFailing`.
4. On success (the task first checks that **every** primary of the cluster returned its row: a partial answer is `failed`, never a usable point): the name (`kingres-rp-<cluster id>-<UTC time>-<n>`, so that two clusters' names cannot be confused, K18's names are free text), the returned `(node_id, group_id, restore_lsn)`, the **map version**, the list of bucket moves with their phase (K21), the count of
   prepared transactions per node (`pg_prepared_xacts` count at that moment), are written to `backup_restore_point` **and** to a catalogue object of the repository (8.1). The WAL of every group that contains the point must be **archived** before the point is
   called usable: the task forces a segment switch on each primary and waits until the segment that holds `restore_lsn` is in the repository (a time limit; a point whose WAL does not arrive is `failed`).

The restore point is therefore a **named, durable, repository-recorded** target, and the console shows for each: time, the groups and LSNs, the moves in progress, whether the WAL has arrived, and whether a **verified backup precedes it** (a restore point that
no verified backup precedes can still be restored to if any backup of each group precedes it).

**What a restore point does not give** (K18, shown on its page): standbys have no point (they are rebuilt); the sequences' values after the point are issued again (13.5); a bucket move in progress comes back mid-way (13.5); the nodes' points are at slightly different moments, so a
statement that touched one node only and committed between the first and last is in one node's state and not another's, which is not a half-committed transaction; transactions whose second phase failed or was deferred are in the restored state as prepared (13.5).

**Frequency** (B-f, B-q and R-P22-1, decided): the cluster has **no schedule of restore points of its own unless the administrator chose one at switch-on**. The restore points are taken **immediately before and after every backup run** (full or incremental; so that every backup has a consistent target next to it and a restore of the backup's end state is always possible) and **before an extension update** (the use that exists today, K19, which the control plane keeps as it is). The owner's note: the schedule is adjustable in the console after the feature is switched on: the Schedules tab adds a schedule of kind `restorePoint` (validated minimum 5 minutes), changes it or removes it; none exists until an administrator makes one. **The cost, stated plainly:** a cluster has as many consistent targets as it has backup runs, two for each, close together around the run; a cluster that takes one incremental backup a day can be restored only to about those two moments a day and to nothing between them (a time of day is never a target for a cluster, R6), and a cluster that needs finer targets adds a schedule in the console. Each point is a short barrier on distributed commits (K18; measured in step 24), two more for every run. **What this means for the recovery point of a cluster, said plainly:** after the loss of a cluster, a cluster restore can reach **only a restore point** (R6), so the loss is **the age of the newest restore point**, which is up to the interval between backup runs (about a day for one incremental backup a day) unless a schedule of restore points is added, **whatever `archive_timeout` is**. The 300 seconds of `archive_timeout` (B-m) bound only the loss of **one group restored alone to the end of its WAL** (14), a case that can break distributed transactions at its edge. The Overview shows the **current cluster recovery point** (the age of the newest usable restore point) next to the archive's lag, the plan of a restore shows the same number as "what it loses", and a schedule of restore points is the way to tighten it (decided, R-P22-1: **the choice is made at switch-on**, with no pre-filled default: the dialog offers "only around backups" and "also every N minutes or hours", shows for each the cluster recovery point it gives (the backup interval for the first, N plus the barrier time for the second) and the barrier pauses a day it costs from the measured barrier time, and stores the answer as a schedule of kind `restorePoint` or none; it stays adjustable in the Schedules tab afterwards).

**A point that cannot be taken around a run** (the preconditions of the list above, `moves_switching`, a timeout) is retried inside the run for up to `restorePoints.waitForMovesSeconds`; if it still fails the run goes on, is recorded "without a point before" or "without a point after", `restorePointFailing` counts the failure, and the report says that the backup has no consistent target next to it: **a backup without a point after it is not usable as the base of a cluster restore** (it can still be the base of the restore of one group to the end of its WAL), the console says so, and **retention counts it as a complete backup** (it is a valid backup of its groups; deleting it would delete data that may be the only copy).

### 11.2a The barrier gate (R-INT-3)

The commit barrier of `kingres.create_restore_point` is raised by four callers in the two releases (phase 19's restore point, this phase's points around every run and its optional schedule, phase 23's cut of a distributed table snapshot, phase 24's cutover). `kingres.internal_restore_barrier('on')` does not wait for or refuse an existing barrier: it increments the generation and takes the ownership (`contrib/kingres_shard/src/ha.c:906-916`), so two callers at once invalidate each other. The owner decided (R-INT-3) that the **total pause of the cluster is capped per minute**; this phase builds the gate, the other phases use it when they merge (phase 19's one step in 0.3.0 needs nothing but its own retry).

- **One lock.** Every caller takes the advisory lock `kingres_cp.lock_barrier` around its call, with a bounded wait of `restorePoints.barrierBudgetSeconds`; a caller that does not get it **pauses its task without holding anything** and tries again at its next pass.
- **The cap.** Every caller writes a row to `backup_barrier_hold` (6.1) when it lowers the barrier: who, when it was raised and the milliseconds it was held. The gate sums the **held time of the last 60 seconds**, and **a caller that would raise the barrier while the sum is at or above `barrier.capSecondsPerMinute` waits** (its task pauses, as above) until the sum falls below the cap; **a barrier that is already up is never cut by the cap** (it falls with its own budget): the cap delays starts and nothing else. Default 15 seconds per minute, 1 to 60, adjustable in the console (`PATCH /backup/settings`, the document row `barrier`). A value that cannot be read **stops new callers and closes nothing** (R1's rule for an unreadable switch).
- **What it costs, stated plainly:** the pause of distributed commits is bounded for the user, to at most the cap in any minute, at the price that a backup run, a snapshot or a cutover may **start later** than its schedule when the barrier was busy; the run's report says "waited N seconds for the barrier gate".
- **A caller uses a point only if `held` was true on every group** when it lowered the barrier; otherwise it drops it and retries (at most three times, then its own failure code).
- **Test:** `TestBarrierGateCap` (callers that together would hold the barrier above the cap: the later ones wait, none is cut, the sum in any minute stays at or below the cap plus one budget) and `TestTwoBarrierCallers` (two callers at once on both majors).

### 11.3 Retention (R11)

`backup_retention` per repository. **Only `complete` backups count**: a failed or running newest full never lets the last good chain expire. A **chain** is a full backup with all the incrementals that depend on it, and **a chain is the unit of expiry**: keep the newest `fullCount` complete chains and every chain younger than `fullDays` days **and** at least one complete chain; expire the **oldest chain whole**, only when the next chain's full is `complete` (and verified when `keepVerified` says the verified one is the older). **`incrementalPerFull` is a cap on the length of a chain chosen at backup time**: after N incrementals the next backup is a full (P6: an incremental depends on its parent, so removing a head or a middle of a chain breaks everything after it, and removing the newest discards the restore points that are wanted, so neither is ever done). Keep the WAL from the oldest kept backup's start on, **by timeline path** (13.1): every `.history` file, and the WAL of every timeline on the path of a kept backup or restore point; keep restore points for the life of the oldest kept backup that precedes them (`keepRestorePoints`), keep **the last verified backup of every lineage and whatever it needs** whatever the other numbers say, **but only for `retention.keepVerifiedDays` days (default 30) after the verification, and only while it is not older than the oldest chain that the other numbers keep by more than that**: a verified backup that someone verified once and never again must not keep its chain and every WAL segment since for ever (verification is only on request, B-i, so the "last verified backup" can be months old); an older verified backup is expired like any other, and the console warns one day before. **The counts are per timeline path**: `fullCount` and `fullDays` count the chains **on the path of the lineage's current head**; chains taken on an **abandoned branch** (after a restore, the old timeline's later backups) are a separate class, kept for `retention.abandonedBranchDays` days (default 14) as evidence and then expired, and they never push a valid pre-restore chain out of `fullCount`. Deletion is restricted to keys under the lineage keys of **this** cluster (8.1: two clusters on one prefix by mistake must not delete each other's objects).

`backup.expire` (subject `repository/<id>`, scheduled daily and on demand) computes the plan from the catalogue, **re-reads the repository's listing and refuses if the two differ** (`catalogue_stale`, then runs `backup.catalog.rebuild` and tries once more), writes the plan into the task detail (what will go, what is kept and why), and deletes **the `complete` marker of a backup first** (so that no planner or restore ever sees a backup whose files are partly gone), then its objects, then, last, the WAL that no kept thing needs (the reverse order of creation, so an interrupted expire leaves extra objects, never a backup without its WAL). It
does not run while a backup, a verification or a restore reads the lineage (`KX-P22-A` and the subject), and deletes nothing during the 30 minutes after a failed verification of the newest backup (a data point: something is wrong, and the old backups are the evidence).
A **dry run** (`POST .../expire?dryRun=true`) shows the plan.

**A full repository.** A repository over `repository.fullPercentFree` is `full`: new backups are refused, the critical alert is raised, and the archive is **not** refused (it is what must not be lost). When the repository is a **directory on the data disk** (acknowledged at its creation, 8.3) the archive could fill the disk of the instances too, so the helper keeps a **hard floor**: below `repository.hardFloorPercentFree` (default 2) of free space it **refuses a push** (exit 1), which is the same case as an unreachable repository and has the same exits (9.5).

## 12. Verification by test restores

**Decided** (B-i, 2026-11-30): **a backup counts as good only after a test restore to a scratch place**; the console shows the **last verified backup**, not only the last backup; and **verification runs only on request**, with no schedule: the product never starts a test restore itself.

Task `backup.verify` (subject `backup/<id>`), on request only (B-i): there is no schedule of verification and the product never starts one itself. Levels, each includes the one before:

1. **Repository check** (cheap, no scratch instance): the engine's `Verify` (every object of the chain against its recorded checksum, the manifest's checksum, the presence of the WAL range's segments and **of every segment between
   this backup's end and the lineage's latest**, the chain's completeness) and the catalogue object against the database row.
2. **Restore and recover** (the scratch restore of 15.3, the same code as a table restore): `Restore` (each downloaded file is first checked against the upload's digest and the input manifests: names, sizes, SHA-256) into a scratch directory with an **explicit end**: `recovery_target_name` the restore point that follows the backup, or, when none follows, `recovery_target_lsn` = the start LSN of the last complete record in the archive with `recovery_target_inclusive = on` (9.2, P19), always with `recovery_target_action = pause` (a **scratch never promotes** and never runs without a target: a no-target recovery ends in promotion, R19), start as a paused hot standby (P10), wait until it
   reaches the target, then run **checks through a loader session**: the manifest checksum of **every file** is verified while the files are restored, `pg_amcheck` on a bounded sample (the system catalogs and the N largest relations, a setting), a count of the databases and their sizes against the manifest, for each distributed table the number of partitions present against the catalogue of
   that group (K20), a read of every ledger registry (`ledger_chain` rows exist), and `SELECT 1` in each database. With the restore point of a full cluster, the same is done **for every group in turn, never together** (the disk and the memory of the scratch place decide: one scratch instance at a time per server, default). **What the report says it proves**: the backup restores **to the tested point**; WAL beyond that point is checked only for **presence** (level 1), not for content.
3. **Combined-directory check** (the restore's own check, run on request at the cost of the time of reconstructing the files): the files are downloaded, **each against the digest of its member that the upload computed and compared with the manifest's checksum** (3.1, T25), combined with `pg_combinebackup --manifest-checksums=SHA256`, and `pg_verifybackup --no-parse-wal` is run on the output (the backup was taken with `-X none`; the WAL range is checked by level 1 and by the restore of level 2). **What it proves, and what it does not:** `pg_combinebackup` does not verify its inputs and computes the output's checksums from the bytes it has just written, so `pg_verifybackup` on the output alone would detect only a write error; the proof of the **stored** files is the per-file comparison against the digests recorded at upload, which this level and every restore do before combining. It does not prove that the data is readable by PostgreSQL: that is level 2.

The result is recorded in `backup_verification`The result is recorded in `backup_verification` (steps, times, the sizes, the first failure) and sets the backup `verified` or `verify_failed` (6.1); a `verify_failed` backup raises `backupVerificationFailed` (critical), is **kept** (R11: it is evidence) and the **next** backup of the lineage is a full one. The alert
`noVerifiedBackup` (warning) is **not raised by default** (B-i): `alerts.noVerifiedBackupDays` has the default 0 (off), and an administrator who runs verifications on a rhythm of their own sets it to 1..365 and then gets the alert when the newest verified backup of any lineage is older than that. The reason: with verification only on request, an alert that fires when none was ever asked for would be open on every cluster for ever. What shows the state instead is in section 21 (the Overview and the badge) and in the restore plan. The scratch restore of a verification **is limited in size and in the time** (`verification.maxGigabytes`, a time limit derived from the probe's measured throughput), refuses when the free space on the server
that was chosen cannot hold it with the reserve (a refusal that the console shows as "no server has room for a verification of N GiB"), and **gives way** (R7) to every task that the exclusion names; it runs on a server **chosen by free space and load, the least loaded first, never the host of the primary
that a failover would most want** (a verification is paused, not cancelled, while a failover runs on that server's group).

A backup that is never verified is shown as **unverified** (not as good), and with verification only on request (B-i) **every backup is unverified until someone asks for a test restore**; the guide says that this is the point of the feature and how to ask for one, from the console and from `kingres-cli backup verify`.

## 13. Restore of a cluster

### 13.1 Targets, the planner and the destination

The only targets of a cluster restore are **restore points** (R6, K18). The assistant lists them from `backup_restore_point` (and, when the system database is not there, from
the repository's catalogue objects, 8.1), newest first, with the groups, the WAL that has arrived, the preceding verified backup and the bucket moves that were in progress. The planner
(`POST /backup/restores/plan`, a read, `kingres_ops`) computes **for each group** the newest **complete** backup whose `end_lsn` is not after the group's `restore_lsn` of the point, its chain, the WAL range
from that backup's start to `restore_lsn`, and **proves** from the repository that every segment of the range is present (an archive hole is the refusal `archive_gap` naming the group, the segment
and the timeline); then for each server it computes the **disk it needs** by the one formula below, the **memory**, the download size and an
**estimate of the time** from the probe's throughput (27 says what the estimate is and is not), and lists **what the restore loses** (everything committed after the point: the plan shows how many hours
that is), **what it rewinds** (the ledger chains, 16), **what it re-issues** (sequences, 13.5) and **what it needs from the administrator** (the confirmations of 13.2). The plan has a digest; the restore starts
only with the digest, so a plan that is stale (a topology change, a new backup, a new restore point) is refused (`plan_stale`).

**The disk formula** (one, used by 13.1, 14 and 15.3). For every instance that a server will host: **need = D + C + W + O**, where
- **D** is the restored size (the total of the manifest of the last backup of the chain);
- **C** is the downloaded chain (the full backup and all its incrementals), because `pg_combinebackup` reads directories and not tar (P7); **with `--link` on the same file system C is not a second copy**: the output hard-links the downloaded files (which is safe here, because the downloaded chain is thrown away after the restore), and the term is only the size of the files that had to be reconstructed, about the size of the incrementals;
- **W** is the `pg_wal` of the restored instance at its bound: with the draining `hold` of 9.2 the replayed segments leave as they are confirmed (P20), so W is `max_wal_size` plus one `archive_timeout` of WAL; without that drain it would be all the WAL replayed since the backup;
- **O** is the old data directory kept beside the new one (B-n: there is no replace mode), its current size including its `pg_wal` (**for a scratch, O is 0**).
Without `--link` that is about **2 D + O** plus the incrementals plus W, that is **three times D when O is D**. The plan refuses a server whose free space is below need plus `restore.scratchReservePercent`, and says which term it counted. **Test:** `TestRestoreDiskFormula` with a file system that holds the data twice but not three times (the plan refuses, and with `--link` it accepts).

**Topology and timelines (the planner's other half).** The restore point is a point **of a topology** and of a **timeline path**:

- **Topology.** The planner reads the topology of the point from the catalogue object of the point (8.1) and compares it with the live one. In place, **a group's primary is restored on the server that the point's catalogue names for it** (the restored catalogue holds that address), whatever server holds it now: after a failover since the point, the old primary's directory is re-made as the primary and the role files, the standby registry and the preferred primaries are **rewritten to match the restored catalogue** (the standbys are rebuilt in step 14 on the servers the catalogue names). The plan lists exactly what will be done for **a group or a server that exists now and not at the point** (its instance is stopped and **kept, never wiped**, listed in the report; it is not part of the restored cluster, and the console says so) and **for a group of the point that has no server now** (the plan refuses with `topology_changed` and the reason, because there is nowhere to restore it). A cluster test does a failover and a server add between the point and the restore.
- **Timelines.** The planner builds the **timeline path** of each group from the `.history` files in the repository, keeps only the backups that lie **on the path before each branch point** (a backup taken on an abandoned branch after a fork is not an ancestor, even when its LSN is smaller), checks that the point's `(timeline, restore_lsn)` lies on the path, and passes `recovery_target_timeline = <the numeric timeline of the point>` explicitly (the default `latest` would follow a newer branch than the point's). A point whose name a standby promoted at an earlier position never reached is refused at the plan. The WAL of a timeline that is on the path of no kept backup is not kept (11.3). A test: a failover, a restore point, a restore, with a backup on each side of the fork.

**Destinations.** (a) **In place**: the same servers and instance directories are replaced. (b) **Into an empty cluster**, for the loss of the cluster: freshly installed servers with the **same server ids
(addresses) as the cluster had**, 13.7. A restore onto servers with other addresses is **not in the first version** (B-g): a server id is its address and the catalogue, the certificates and the cluster
registry all carry it; the cost, read from the README's replacement sequence (`kingres.remove_node` and registering a new address node by node, `contrib/kingres_shard/README.md:4433`), is a project of its own.

### 13.2 The task `backup.restore.cluster` (R3, R15, R16)

Subject `cluster/backup-restore`. **Typed confirmation** in the request: the word `restore`, the cluster name, the restore point name and the plan digest, plus five acknowledgements that the dialog shows and the API requires as booleans:
`acknowledgeDataLoss` (all changes after the point on every group), `acknowledgeDowntime` (every group is stopped for the duration; the estimate is shown), `acknowledgeLedger` (16), `acknowledgeSequences` (13.5), `acknowledgeStandbys` (they are rebuilt). The task is run from a
**journal** (R15, K11) so that the loss of the system database in the middle is not the loss of the task; its steps, in order, each repeatable:

| # | Step | What it does | Interruptible / cancel |
|---|---|---|---|
| 1 | Plan and fence | Re-reads the plan and checks its digest; writes the journal on the executor (the manager leader's server) and **mirrors it to every server** (so another server can continue, 13.3); writes the **restore marker** on every server over the internal API (13.3) | Cancellable until step 4 |
| 2 | Preflight | Free space, helper and credentials present on every server, repository ready from every server, the instances' states, **no unfinished task** except this (KX-P22-C), and **no live transfer of phase 24 that is not `finished` or `abandoned`**: the plan lists them and the restore refuses with `transfer_active`, unless the request names them (`endTransfers: true`), in which case every such transfer is set to `broken` in the **journal** before anything is replaced and **again in step 11** (the restored system database brings the old record back) | Cancellable |
| 3 | Sequences, first reading | If the cluster still answers: reads `last_value` of every sequence of every user database on every primary through safe sessions (K29) into the journal, with the time; used to compute the rate of use (13.5) | Cancellable |
| 4 | Hold | Puts the hold rules on every instance (`HoldRules`, K3: new clients cannot connect; the service and replication can) **and ends every existing client session** (`pg_terminate_backend` of the sessions that are not the service's or replication), so that nothing but the service role can write; **then, at the end of this step, reads the final `last_value` of every sequence again** (the clients are out and the instances are still up: this is the reading that 13.5 uses, and it is a read of the live primaries, which changes nothing in any data directory) | Cancellable; **last cancellable step** |
| 5 | Stop | Stops every instance, standbys first, then primaries, then the map group, with a fast stop; kingresd stays up; marks each instance `restoring` in its role file so that the supervisor does not restart it (and a kingresd that restarts reads the marker at boot and does the same). **From here the task is committed** (`Committed`, a mark written with `SetMark`, K10): a failure pauses it instead of failing it | **Point of no return** |
| 6 | Restore the primaries | For each group in turn (`maxParallelGroups`), `Restore` (the engine) the chain into `pgdata.restore-<id>` beside the old data directory (**side by side**; there is no replace mode, B-n; a server without room for both copies is refused at the plan), on the **server that the point's catalogue names for that group** (13.1), with the **settings given as options of the start command and not in any file that survives** (`-c recovery_target_name=<point>`, `-c recovery_target_timeline=<the numeric timeline of the point>`, `recovery_target_action = pause`, `restore_command` = the helper's fetch, `hot_standby = on`, **`archive_mode = always` with the helper in state `hold`** (R20, 9.2: restored segments drain, new-timeline names wait), **`summarize_wal = off`** (so that the promotion of step 9 waits for no summarizer, P18; it is turned on in step 12), `kingres_shard.recovery_interval = 0` and `deadlock_check_interval = 0` (P17); any restored `postgresql.auto.conf` is **deleted**, because it is read after `postgresql.conf` and would beat the managed block) | Interruptible (kills the restore in hand; the old directory is untouched) |
| 7 | Swap | Renames `pgdata` to `pgdata.before-restore-<id>` and `pgdata.restore-<id>` to `pgdata`; writes the managed files for the restored instance **with the archive block present and the state `hold`** (the helper exits 1 until step 12 releases it, so the instance can start and promote with archiving **on** and nothing pushed too early; P15), and re-applies what phase 20 keeps beside `pg_wal` (K31) | Repeatable |
| 8 | Start paused | Starts every restored primary (they replay to the named point and **pause**, P10), waits until each has **reached its own `restore_lsn`** (`pg_last_wal_replay_lsn()` against the point; a group that stops short of it, or goes past it, fails the step with the group's name) | Interruptible; a timeout per group derived from the WAL size |
| 9 | Promote | **The groups other than the map group first**, then the map group, with `pg_promote()` (the history files in the repository decide the new timeline number, **[Needs verification]** T8); the new timeline's `.history` file and its first segments are **held** in `pg_wal` as `.ready` (R20); `max_logical_replication_workers = 0`, **and the recovery and deadlock workers stay off** (`recovery_interval = 0`, `deadlock_check_interval = 0`, P17: the recovery worker would otherwise resolve prepared transactions and move bucket moves on its own schedule against the catalogue's addresses while other groups are still paused) | Repeatable |
| 10 | Claim | On the restored map group primary: `SELECT kingres.promote_node(<its node id>)` until it answers `already` (K18); every kingresd on every server is asked to **exit and be restarted by the unit** (the manager only, the instances keep running: the unit's own documented way, K5) so that the leader takes over and raises the ledger term (K24) | Repeatable |
| 11 | Reconcile the system database | With the engine's gate closed (the leader does not claim tasks yet): every task of the restored system database that is `pending`, `running` or `paused` is ended as `failed` with the code `superseded_by_restore` and a text (a failover or a rebalance of the past must not resume over the new reality); open alerts that name servers or tasks are re-evaluated by the monitor; the schedules' `next_run_at` are moved to the future; **this restore is recorded** into the system database (`Record` with the id announced at the start, K11) with the steps already taken | Repeatable |
| 12 | Resolve | On the map group primary: `SELECT kingres.recover_prepared_transactions()` (K18), `kingres.resume_bucket_moves()` (13.5), `kingres.check_cluster()` (its findings are the report); then the **apply workers and the recovery and deadlock workers are allowed again** (the temporary settings are removed and each primary is restarted once, inside the downtime) and **the archive helper is released** (state `active`: the held history file and segments are pushed in order, R20) and **`summarize_wal` is turned on in the new primaries** by a reload (the managed block, 9.1a) | Repeatable |
| 13 | Sequences | Raises each sequence to `max(restored, final value + margin)` where the **margin is computed from the rate observed between the first reading (step 3) and the final one (the end of step 4)** (at least 1000, at least ten times the observed use per second times the time between the readings, and at least the 32 values that a sequence pre-logs); the report lists the number raised and the largest jump | Repeatable |
| 14 | Rebuild the standbys | The existing standby build (K7) for every group, from the restored primary, with a new slot; the old standby directories are removed after the build | Repeatable |
| 15 | Ledger | Section 16: the divergence is raised and the acceptance text is shown; **the task does not wait for it** | |
| 16 | Open the gate and verify | Opens the engine's gate, switches the hold rules off (`Unquiesce`), runs the checks of verification level 2 against the live cluster (counts, `check_cluster`, a read of every database) | |
| 16a | Archive confirmation | Waits until the **history file of the new timeline and the first segment** of every group are in the repository (a time limit; `archive_timeout` and `pg_switch_wal()` on each new primary force the segment) and **checks that `SHOW archive_mode` and `archive_command` equal the managed values** (an overridden value is `failed`, never a silent "active") | Repeatable |
| 16b | First full backup and restore point | Takes **a restore point inline** (the call of 11.2 made by this step itself: it is a step of the restore task and not a task of the backup kinds, so the refusal of 6.3 does not apply), waits for its WAL to arrive, then **removes the markers on every server (the fence ends)** and ends the restore task; as its **last act** the task submits a **full backup of every group** as an ordinary `backup.run` (trigger `afterRestore`, allowed because the restore is finished; the plan says so: R19; B-p). It does not wait for that backup, because holding the fence for hours would hold failovers; a failover after the fence ends ends that group's backup (R7) and the tick starts it again. Until the first completes the report says "**not restorable to a point before this backup**", and the planner refuses any backup that is not on the target's timeline path (13.1) | Repeatable |
| 17 | Report | The report of what was restored, lost, re-issued and left to do; the old data directories are listed with their size and **kept until the administrator removes them** with `backup.restore.cleanup` (typed), never by a timer | |

**A failure** leaves exactly what the table's "committed" mark says: before step 5, nothing changed except the markers (removed by `OnFail`); after it the task is **paused**, the old directories are intact (side by side: **nothing in them is ever started or modified by the restore**, so they are exactly what the instances were when they were stopped), and
the console shows the one-click choices: resume, or **roll back** (rename back, start the old instances as they were: valid until step 9 promoted the first group, after which the old data is an alternate history and the rollback is a new restore). A server that is lost in the
middle is the case of 13.3.

### 13.3 The fence and the journal (R15, R16)

The restore **replaces the system database that holds the tasks, the leases, the failover bookkeeping and the settings**. Three things follow, each with the mechanism:

- **The state of the restore is not kept in the system database.** `<data-dir>/restore/journal.json` on the executor and a mirror on every other server (one small JSON, rewritten with an atomic rename after each step, no secret, the sequences'
  snapshot in a separate sealed file beside it): the pattern of the failover journal of the map group (K11). The task record in the system database is **announced** at the start with a reserved id (`ReserveID`) and **recorded** in step 11 into the new system database
  (`Record`/`Settle`, K11); until then the console reads the journal through the internal API of any server.
- **The failover and the election stand down.** From step 1 every server has `<data-dir>/restore/active.json`, which carries the **scope**: `{scope: "cluster"}` for a cluster restore (and for the restore of the **map group**, whose loss takes the system database with it, so that nothing else can be decided anyway), `{scope: "group", groupId: g}` for the restore of one instance. The code that decides reads it **locally and at the moment of the decision**: the automatic failover loop returns "restore in progress" without a decision
  (the file is read where `AutoView` is built, K12; **with a group scope only the servers of that group are held back from a failover of that group, and the evaluation of every other group goes on**), the manual failover and `restorePreferredPrimaries` and every server-changing REST operation answer 409 `restore_in_progress`, the leader election does not claim the manager role on a server that has the marker (the leader that began
  the restore keeps its term until step 10 and then every server exits and restarts, with the marker still there, and **the executor continues from the journal**), the instance supervisor does not restart an instance whose role file says `restoring` and **reads the marker at boot**, so a server that was down or crashed after the markers were written is covered when it starts, and the engine's gate (K9: `engineGate`) stays closed on a server with the
  marker except for the task that the journal names. In the system database the exclusions KX-P22-B to KX-P22-D (6.3) say the same, but they are the second line because that database is the one being replaced.
- **An executor that dies.** kingresd is restarted by the unit (`Restart=always`, K5) and **continues from the journal**. A server that is lost for good is replaced by `kingres-cli backup restore takeover` on another server (typed, audited, `kingres_admin`): it reads its mirror of the journal, checks that the
  last entry is not newer than the one the other servers hold, and continues. The journal is **never** the only copy of anything that matters: the restored data is in the repository.

**The restore epoch (live transfers, phase 24).** A live transfer applies each source transaction together with a progress row in the **same cluster transaction**, and its source slot confirms a position that is never ahead of that row; after a restore to an earlier point the restored progress row is **older than the slot's position**, so the transactions between them would never be sent again and the receiver's "skip what is not above the row" rule cannot see the gap. This phase therefore keeps a **restore epoch**: a counter `restoreEpoch` in `kingres_cp.cluster_setting`, read at plan time, **incremented by every cluster and instance restore** (the new value is written to the journal at step 1 and into the restored system database in step 11, because the restored value is the old one) and **recorded by phase 24's keeper in the progress row of every transfer when it starts and at every pass**. **What this design relies on from phase 24:** its keeper **refuses to resume** (state `broken`, a loud alert) when the epoch in a progress row differs from the current `restoreEpoch`; that check also covers a point-in-time recovery done by hand, and it is the one that does not depend on this phase's refusal having been remembered. The restore of a **database under a new name** (15) does not touch an existing target and needs no epoch. Test: `TestRestoreBreaksTransfer` (a cluster restore under an active incoming transfer: refused; with `endTransfers` the transfer is `broken` after the restore, and a keeper that ignores the epoch is the failing case).

**Note of 2026-12-06: the part of the restore in which the system database is stopped (decision a).** The first cluster tests found that the task engine records every step of a task in the system database, and the system database is one of the instances that step 5 stops: the engine could not write "stop is done", the task ended with "connection refused" after the stop, and the five tests that go beyond it waited for a task that never ended. Two ways were named: (a) the steps from the stop to the claim run as one engine step, or (b) the engine keeps a local journal for the writes it cannot make and replays it when the store is back. **Choice: (a).** It is the pattern the task engine already has for the stop of the map group in a failover (one step, `ExtendLease` for the time the store cannot be reached), the journal of 13.3 is already the record of what was done (each part of the step is repeatable and is skipped when the journal says it is done), and (b) would change the engine for one kind. (a) does not lose the resume after a crash in the middle, because the resume of this part was never the engine's: the engine cannot claim a task whose store is stopped. The rules, as built:

- Steps 5 to 9 and the writing of the restore's own task into the restored system database (the first half of step 11) are **one engine step** ("Stop every instance, restore and replay every group and promote them, the map group last (point of no return)"). The commit mark is written, and the lease extended (`restoreWindowCover`, six hours), at its start; the stop reads the repository and the servers of the primaries into the journal first; the parts are `stop`, `prepare`, `swap`, `start`, `promote` and `reconciled` in the journal, and each is skipped when it is done.
- A failure inside the part ends the run with its error; the engine cannot pause the task either (its store is stopped), so the journal is the record and the restore is continued by **starting kingresd again**. A kingresd that is started again on the executor goes on from the journal on its own (`Tasks.ContinueWindow`, called after the start of high availability, repeated every ten seconds while the part is unfinished): it runs the same function with a detached environment (`task.NewDetachedEnv`: no store, the lease of a continued run), and when it has written the task into the restored system database the leader takes the task over after the lease and goes on with the claim step. This is the "the executor continues from the journal" of 13.3.
- The calls of the restore to the other servers (`backup/restore/fence` and `backup/restore/instance`) have the policy `LeaderOrRestoreExecutor`: while the system database is stopped no server can read the catalog or knows the leader, so a server also accepts them from the executor that its own journal and marker of the restore name (a kingresd that was started again goes on from its journal and has to reach the others).
- While the part runs, **no task can be read through the API** (the console shows the restore from the journal through the internal API of any server, 13.3, which stays). Pause, resume and rollback through the API exist again after `reconciled`: the groups are promoted by then, so a rollback is refused (`restore_promoted`) and a resume goes on from the step that failed. **What is not built:** a rollback or a resume of a restore that failed inside the part while the system database is stopped (they need the system database to read the task; the way out is the restart of kingresd, which continues, or the manual rename back of the old directories that the report names). A takeover by another server in this part reads the mirror of the journal (13.3) and is not built either.

### 13.4 The system database and the map group

The system database is part of the map group's instance, so it is restored by the same steps; there is no separate "system database restore". What is special is only what ADR 0025 and the operator guide already say (K24):
the publisher of the ledger **refuses to sign** when the restored database holds fewer checkpoints and events than were published, raises the critical alert `ledgerSignerUnavailable` with a sixteen-digit confirmation, and an operator writes it into `<ledger-keys-dir>/accept-restore` on the host of the
leader. The restore **does not write that file**: the ADR distrusts the system database that a REST call would be authorised against and **no REST operation exists for it by decision**; the restore's report prints the alert's confirmation and the path and says so. The **logs fork against what was published** and the signed event `restore-acknowledged`
says so (K24); the guide's text "restart every kingresd after the restore" is step 10. **Certificate authority and other files** that are not in the PostgreSQL data directory (`pki/ca.key`, `revoked.json`, the ledger keys: K25) are **not touched by an in-place restore** (they are not in the data directory
that is replaced) and are restored from the control files only in the empty-cluster case (13.7).

### 13.5 Prepared transactions, sequences, bucket moves, the map group

- **Prepared transactions** (K18): the restore point guarantees no distributed transaction was between its first `PREPARE` and its second phase at the point; transactions **whose second phase failed or was deferred** are in the restored state as prepared and are
  resolved by `recover_prepared_transactions()` in step 12 after every group is up (it needs every primary). The report shows the count against `backup_restore_point.prepared` and what was committed or rolled back. A prepared transaction with no coordinator record (an in-doubt
  one from before the point whose coordinator was on a group that is restored to an earlier time) is left prepared and **listed**, never resolved by guess (the extension's own rule; **[Needs verification]** T18's variant).
- **Sequences** (K18: "the values handed out after that point are handed out again"; the sequences behind a distributed table's columns are node-local, fact F18 of `docs/design/data-export-import.md`): this is a real risk when something outside the database
  (an order number printed on a receipt) holds a value issued after the point. For an **in-place** restore the task reads every sequence's `last_value` **twice from the live primaries**: at step 3 and at the **end of step 4**, after the hold rules are in and every client session has been ended (only the service role can then advance a sequence, and nothing started in step 4 can write a value after the reading except the service role's own work); it sets each restored sequence to `max(restored, final + margin)` in step 13; the margin comes from the **rate observed** between the two readings and is at least 1000 and at least the 32 values that a sequence pre-logs, so a value is not issued twice even on a busy cluster. **The old data directory is never started**: it is the only copy of the pre-restore state and stays exactly as it was stopped. If a reading **after the stop** were wanted, it would be a **copy** of the directory started as a scratch, and its disk (one more D) would be in the formula of 13.1; the design does not do it. In the **empty-cluster** case there is nothing to read, and **the dialog and the report say in plain words that the values after the point will be issued again**. **[Needs verification]** (T18) that the kingres_shard
  sequences of distributed tables and the extension's own counters are all reachable through `pg_sequences` and that `setval` on a node-local sequence does not disturb the router.
- **Bucket moves in progress** (K18, K21): a move that was in `copying`/`catching_up`/`switching` at the point comes back mid-way **but its logical replication slot does not** (P9: slots are not in a backup), and the **subscription** on the target is a catalogue row that
  came back with the target's data and would start an apply worker as soon as the promoted instance runs. Step 9 therefore starts with the apply workers off (`max_logical_replication_workers = 0`), step 12 calls `resume_bucket_moves()` (which undoes a move that had not reached its switch and
  finishes one that had, K21) and the apply workers come back afterwards (one more restart of each primary inside the restore's downtime). **[Needs verification]** T18: the restore point taken in each phase of a move, restored, and the result checked for lost and duplicated rows, with the slot absent. This is the largest
  open question of the cluster restore; if `resume_bucket_moves()` cannot handle a missing slot the restore refuses a point whose `moves` list holds a move in `copying`..`switching` (the plan says so and offers the next older point), and the scheduled point **avoids** the switch (11.2).
- **The map group**: `promote_node` as K18 says (the restore ends on a new timeline, which is what tells the catalogue that a node was promoted without it); the map version and the catalogue term move forward by the extension's own functions; `sync_catalog()` is **not** needed (a physical restore carries the catalogue,
  unlike a dump, K20).
- **Time**: the nodes' points are at slightly different moments (K18), so the restored cluster is "no half-committed transaction", **not** "one instant"; the report says so.

### 13.6 What else must follow an instance

- The **WAL directory** of phase 20 (K31): the restore puts `pg_wal` where that server's configuration says (a symlink recreated from the server's setting), and refuses a server whose WAL root is not mounted or not empty for it, with the checks phase 20 defines; **[Needs verification]** against the built phase 20.
- **Tablespaces**: KingresDB creates none; a tablespace mapping is not offered (the engine refuses a backup that has a non-default tablespace, with the reason, rather than restore it wrongly).
- **Memory profile and other managed settings** are in the managed files and come back with the system database's state (K2): the restored instance starts with the managed file that `kingresd` renders from the restored settings.
- **The preload list**: the instance starts with the library list it had at the backup; the cluster's list in the restored system database may be newer (a library added since): the restore reads both, starts with the instance's own list (so it starts) and raises the existing alert for a server whose list differs from the cluster's.

### 13.7 Into an empty cluster

For the loss of the cluster. The administrator installs the packages on **servers with the same addresses**, and on the first server opens the setup in the mode **restore from a repository** (a third mode of the existing setup task, which
is kept in a `FileStore` because it must exist before the system database does, K11): enters the repository (kind, endpoint or path, credentials, and the encryption key if there is one, section 17), the setup reads the **identity file** and the **catalogue objects** (8.1), shows the cluster's name, the servers it had, the restore points
and the backups, the administrator chooses a restore point, and the setup then: restores **the control files** (`pki/`, `ledger/keys` and the journals) onto each server before the first start (so that the certificate authority is the old one and the servers' certificates stay valid: they carry the same addresses), joins the
other servers in a restore-member mode (a join token as today), and runs steps 6 to 17 of 13.2 with the difference that there is nothing to stop, nothing to snapshot and no old directory to keep. **[Needs verification]** (T23, an end-to-end test on three fresh machines, run early, build step 1): that the setup's join and the certificate steps can be given an existing authority and existing server identities. **If they cannot, the first release ships the guided manual procedure (decided, R-P22-2):** the identity step (installing the old authority and server identities before the first start) is a documented checklist that the console's assistant generates for the repository and the restore point the administrator chose, and the task automates steps 6 to 17; B-b is not narrowed, because the destination ships. T23 decides which of the two shapes ships, and the build order keeps it in step 1.

**An unencrypted repository has no control files.** The control files (`pki/ca.key`, the ledger keys, the journals) are put into a repository **only when it is encrypted** (10.5): a certificate authority key must not sit in a store anyone with write access can read. For a repository created with `encryption.mode = none` (B-o), destination (b) therefore **needs the administrator to supply those files from their own backup of them** (the operator guide already requires that backup, K25) through the setup's restore mode; without them the setup says so **before it starts** and does not begin. The creation dialog of an unencrypted repository says in one sentence that it **cannot restore into an empty cluster by itself** and that the console's assistant lists the files to keep.

### 13.8 What it takes, in time and space

`time(restore) = download(chain) + (combine) + replay(WAL since the backup) + start + checks`, per group, groups in turn. `download` is `size / min(repository read, network, disk write)`; `replay` is `WAL bytes / replay rate`, the part that depends on the write pattern since the backup (an incremental
every day and a restore point around each backup run keep it to hours of WAL, not days); the plan's estimate uses the probe's measured read rate and a **conservative** replay rate that is a setting until step 24 measures it. **No figure is promised here** (27): a 500 GB group over a 1 Gbit/s link is about 70 minutes of download alone, and the whole is "hours
for a large cluster, minutes for a small one", which the console shows as an estimate with its inputs.

## 14. Restore of one instance (to the end of its WAL)

For a group that lost **every copy** (the primary's disk and every standby), the other groups being fine. A single instance is restored **only to the end of its WAL** (the archive's end), never to an earlier point (R6): a group that goes back alone breaks distributed transactions and the bucket map.

Task `backup.restore.instance`, subject `cluster/backup-restore` (one restore of any kind at a time), `kingres_admin`, typed confirmation (the word `restore`, the group id and the **last archived time** that the plan states) and `acknowledgeDataLoss`:
the data **after the last archived segment of that group is lost**, and **a distributed transaction that touched this group and one other may now be partly there** (the other groups kept their half: this is a bound of the feature, stated in the confirmation, and `kingres.check_cluster()` and
`recover_prepared_transactions()` find what they can find; what cannot be found is not found). The **estimated loss** is the age of the last archived segment plus the last segment's fill time, which `archive_timeout` bounds; a cluster that cares sets it.

Steps (journalled like 13.2 because the map group may be the group in question): the disk of the target server is checked with the formula of 13.1 (O is the lost instance's directory when it still exists); fence the group only (the marker is on every server with the scope `group` and the group id, because a failover of **that** group must not run; **a failover of any other group is not refused and an instance restore of hours does not hold up the cluster**, the rule phase 20 applies to its own move), restore the newest backup and all WAL to the end of the archive with
`recovery_target_timeline` = the numeric timeline of the end of the archive's path and an **explicit end** (`recovery_target_lsn` = the start LSN of the last complete record in the archive, 9.2, **`recovery_target_inclusive = on`** (P19), action `pause`, then `pg_promote()` only after the replay LSN has reached that record and the archive's last timeline matches; `summarize_wal` is off at the promotion, 9.1a), so that a short archive is FATAL and never a promotion with a truncated history, **promote**, `promote_node`, `recover_prepared_transactions`, `resume_bucket_moves`, rebuild the standbys, the archive confirmation, **the first full backup** (13.2 steps 16a and 16b), the ledger (16) for the chains of that group, report. For the **map group** the steps of 13.2 that restart every kingresd and the
acceptance of ADR 0025 apply. The restored instance is created **in the same instance directory on the same server** (the server's disk was lost or reinstalled; **replacing the server by another address is the cluster destination's open question**, B-g).

## 15. Restore of one database and one table

### 15.1 What it is

A physical backup is a backup of an instance and PostgreSQL cannot restore one database or one table out of it into a running instance (the roadmap's first fact). So a restore of a database or a table is: **restore the instance(s) to a scratch place at the wanted point, read the object logically from there, and load it into the live cluster under a new name**. That
gives the owner's wish (incremental, and per database and per table) at the price of one scratch restore of an instance for every such restore, and for a distributed table **an instance of every group**.

Task `backup.restore.table` / `backup.restore.database`, role `kingres_ops` or higher **and** a database role with the right to create in the target database (the signed-in role, as the import of phase 14: fact, `docs/guide/operator-guide.md:316-319`; a role that is superuser, replication or bypassrls is refused as there). The request: the database, the
tables (or all), the **point** (a restore point; or a **time** or an LSN when the target database holds **no distributed table** and the group is one: the planner decides, R6), the **new name** (a database name, or a schema and table name in a database), the options (indexes, constraints, sequences; the data only or the schema only). **The request has no way to name an existing object** (R12): the first
version never overwrites; the administrator renames or copies rows with SQL, and a "replace" is a later decision.

### 15.2 The plan

The planner reads, from the **live** catalogue (`kingres.*` through safe sessions, K29), what the object is: a **distributed table** (buckets in several groups), a **reference table** (whole on every node), a **local table** (on one node), a **ledger table** (a local table with triggers, fact F14 of `docs/design/data-export-import.md`), a user-partitioned table (its leaves), and the groups that hold it **now**. It then decides which scratch restores are needed **at the
point**: the map group first (its catalogue at the point says which buckets the groups owned **then**), then one scratch per group that holds partitions of the table at the point (**the buckets owned at the point, not now**), or one scratch of any group for a reference table, or the one group for a local table. The planner shows each scratch's size, the server that will run it, the disk and memory reserved, and the estimated time (27).

### 15.3 The scratch restore (R13)

The scratch place is **below `/var/lib/kingres`** (the only writable path, K5): `<data-dir>/restore-scratch/<restore id>/<group>/pgdata`, next to the instances, on **a server chosen by the leader**: the one with the most free space and the least load among those that **hold no primary under a failover** (K12's `Unfinished`) **and have the memory**: the planner reads the server's **available memory, cgroup-aware** (the field that phase 21 adds to the server's info, one function with phase 20's calculator) and refuses a server where `restore.scratchMemoryMegabytes` does not fit under the calculator's `left` (409 `scratch_no_memory`), because the scratch is outside the budget that phase 20 computes from the managed instances; **this design relies on phase 20 stating that its physical memory `M` is that one function**,
and whose `restore.scratchReservePercent` of free space remains after the reservation (the staging area's reservation and reserve, K17, are the model: a reservation that grows with the bytes written; the writer that exceeds it fails and its neighbours do not). One scratch at a time per server (the default; a setting). The directory has a marker like the instances', and **`sweepScratch`'s rule** (K8: orphans of a killed kingresd are
removed by age and by a postmaster that no longer has a live task) is extended to it. The disk need is the formula of 13.1 with O = 0 (the restored size, the downloaded chain, the bounded `pg_wal`, the reserve); (P7: `pg_combinebackup` reads directories; with `--link` on the same file system the inputs are the outputs and **no second copy** is made, which is safe here because the downloaded chain is thrown
away; **[Needs verification]** T20 against `--copy-file-range`/`--clone` on the file systems in use).

**How the instance is made safe** (every item is a line of the scratch's own `postgresql.conf` that **replaces** the restored one (deliberate for a scratch: the restored files are deleted first and the restore itself writes this file, so no restored file can override it; an instance that will be promoted uses start options instead, 13.2 step 6): the restored `postgresql.conf`, `postgresql.auto.conf` and the managed files are **deleted** before the first start, so nothing that the live instance carried can act):

- `listen_addresses = '127.0.0.1'`, a free loopback port chosen at the start (the way of `ScratchStart`, K8: **a race between the choice and the bind is retried**), **plus a unix socket in `/run/kingres/<scratch id>`** (0750; the path is short, which was the reason `ScratchStart` has none, K8) with `pg_hba.conf` `local all kingresd peer map=scratch` and a `pg_ident.conf` that maps the service user to the role `kingresd` (the restored data
  has that superuser, K4); the TCP port has `host all all 127.0.0.1/32 reject`, so a process of another user on the machine cannot connect. **[Needs verification]** (T19) that the restored instance accepts a `peer` login with a freshly written ident file (it must).
- `archive_mode = off`, no `archive_command`, no `restore_command` except the helper's fetch with `--restore <id>`, which **only reads** (the helper refuses a push for an instance id that is not registered live, R4's second defence).
- `recovery_target_name | time | lsn`, `recovery_target_action = pause`, `recovery_target_inclusive = on` for a named point, `hot_standby = on` (P10: without it the server would **shut down** at the target); the instance is a **paused hot standby**: read-only, never promoted, so **no worker that starts after recovery runs** (P10) and **no write is possible**.
- `max_logical_replication_workers = 0`, `max_wal_senders = 0` (but **not below the values the restored control file records**, P12: `max_connections`, `max_worker_processes`, `max_prepared_transactions`, `max_locks_per_transaction`, `max_wal_senders` are read with `pg_controldata` from the restored directory and used, because a hot standby needs at least the primary's values); `shared_buffers` and `work_mem` from
  `restore.scratchMemoryMegabytes` (a quarter to buffers), `fsync = off`, `full_page_writes = off`, `autovacuum = off`, `track_counts = off`, `shared_preload_libraries` **as the source instance's** (the extension objects in the databases need the libraries, K8's reason) with the **background workers of kingres_shard and kingres_ledger not able to start because the instance is in recovery** (**[Needs verification]** T19: that every worker of
  the libraries is registered to start after recovery; if one starts at a consistent state it would run in the scratch against the **addresses of the live catalogue**, so the test is a network capture, and a worker that fails it is switched off by a setting the library gets for this purpose, a change of the extension that this design lists as a possible step 1 task).
- The loader's sessions set `kingres_shard.enable_routing = off`, `enable_distributed_scan = off`, `enable_distributed_merge = off` (the extension's own switches, K20 and the README) and **read the partitions directly** (`COPY (SELECT ... FROM ONLY <schema>.<partition>) TO STDOUT`, the list from `pg_inherits` of the parent, K20: the scratch's parent holds only that node's attached partitions), so that a read never goes through the catalogue's addresses to a live node. A session
  to a scratch passes the extension guard (K29) before anything is read in a database whose owner is not trusted, the calls are schema-qualified and typed under `cluster.SafeSession`'s `search_path`, **and the session is read-only by the instance itself** (a paused hot standby rejects every write), so the superuser in it can read but not change anything.
- The scratch has **no route to the live data directories**: a path check (`filepath.EvalSymlinks` of the restore directory is below `<data-dir>/restore-scratch`) and a refusal of a directory that already exists.

**Time to the target**: the replay is `WAL since the backup / replay rate` (13.8); the step waits for `pg_is_wal_replay_paused()` and the replay LSN, with a derived timeout; a **cancel** kills the scratch (an `Interruptible` step, with the instance stopped `immediate` and the directory removed), and the leader's change pauses the task (11.1).

### 15.4 Reading and loading

**Shared code (phase 23).** The table and database restore keeps the phase 14 import path as it is and its private name `kingres_import_...`; it **registers its private database through the one registration function** that phase 23's step 4 generalises (four prefixes, one `IsPrivate`), and is rebased on that step when it lands; this phase uses no private-name code of its own. It does not use phase 23's `adoptCopy`, because a restore loads rows into a new object through the import and does not adopt a copy of a database.

The reading side is a **restore reader** that produces, from the scratch instances, what the phase 14 import expects: the **catalogue and the schema** from the map group's scratch (the facts, the table definitions, the distribution method, colocation, reference status, time-partition policies, sequences: the structures `dbFacts.catalog()` builds in `internal/ops/dbexport_build.go:100`) and the **data** of each
table, group by group, as the export's data entries: a stream of `COPY ... TO STDOUT` per partition, one scratch at a time (the disk), written into the **sealed staging area** of phase 14 on the leader (K17: quota, reserve, janitor, `maxFileBytes`). The load is the existing import (14c) of that archive **under a private name that is renamed to the new name at the end**, with its classifier, "distribution before data" and checks, and its list of what it does not restore
(owners, grants, functions, triggers: `docs/guide/operator-guide.md:319`).

**[Recommendation]** reuse the import path (option A of spike S-R1) because it brings the classifier, the rename and the checks that phase 14's reviews settled, and because the archive is something an administrator can also download; its **bounds become the first version's bounds**: `maxImportBytes` 100 GiB and `maxFileBytes` 20 GiB per staged file (the settings of phase 14 in `docs/design/data-export-import.md`, lines 340 and 352-354), so a table above them is refused with a message that says so and offers a
**second path** (option B): a direct loader that streams from the scratch through `COPY ... FROM STDIN` into a table that the restore has created by the import's DDL path (the row router distributes the rows, fact F7 of `docs/design/data-export-import.md`) without staging, with the loss of the import's atomic checks and a stated "all or nothing by drop": a failed load **drops the new table**, nothing else is touched. Spike **S-R1** (build step 12) decides whether the
export code can be driven from the scratch or whether a thin reader over the same functions is written; **[Needs verification]**.

**What is consistent** (the export design's statement, adapted): the groups are all at **one restore point**, so a distributed table is one consistent set (no half-committed transaction) with the K18 limits; a **time** target for a database without distributed tables is the statement-level consistency of the one group; prepared transactions that are in the scratch as prepared are **not in the data** (their rows are invisible) and the report says how many there were and which groups.

**The new name** in the live cluster: a distributed table keeps its sharding method and **its colocation group when the colocation target exists**, otherwise a new group; a reference table is created on every node; the new objects count against the usual limits and the usual table operations lock. The report lists the new name, rows and bytes per group, what was **not** restored, and the restore point.

### 15.5 Ledger tables in a table restore (B-j)

The ledger tables are **not carried by logical tools** (K22): a restored ledger table is a plain table with its rows and **no chain, no capture trigger, no registry entry** (the import design drops the policy as it does for a restored database, K22), and the report labels it **"restored as an ordinary table: not a ledger"**. The administrator who needs the chain back restores the **database or the cluster** (a physical restore carries the ledger tables, K22). **Decided** (B-j, 2026-11-30): restoring a ledger table by itself **is allowed**, and the label above is shown in the plan, the report and the console.

## 16. The ledger

What the ledger records and what a restore to an earlier point means (K22, K23, K24), per kind of restore:

- **Restore of a cluster or of a group that holds a ledger chain** (13, 14): the database of a chain goes back to an **earlier state of the same chain**. The chain's blocks after the point are gone; the signed checkpoints and the aggregate log that the leader **published** (to its mirrors and the anchors) are **not**. When the leader's publisher compares what the database holds with what it published it finds that the chain **does not extend its published log**: the
  chain is `diverged`, the leader **stops signing that log**, raises `ledgerChainDiverged`, and keeps serving what it published (K23). The restore's report lists every database and group with a chain and **what each recorded after the point** (blocks and entries lost: the published log's size against the restored chain's), and the restore asks for `acknowledgeLedger`.
- **The administrator's acknowledgement** is the existing operation (K23): `POST /databases/{db}/ledger/chains/{shardGroupId}/acknowledge`, `kingres_admin`, `confirm` equal to the database name and a **reason**, which starts `ledger.epoch.start`: the old log is closed with the signed event `epoch-closed`, a new epoch opens. The restore assistant shows the **list of acknowledgements still open** and links each; it **does not make them** (the point of the acknowledgement is that a person states what happened). The
  anchors' Object Lock copies and the mirrors still hold the old checkpoints: a verifier sees the old epoch ending, the event, and the new epoch starting, which is what an honest restore looks like from outside.
- **The system database** (13.4, K24): `ledgerSignerUnavailable` and the `accept-restore` file; the event `restore-acknowledged` carries the counts and the sums of the two states and the operator's reason; the aggregate log and the events **fork** against what was published and the event explains it.
- **A restored database has the same `chain_id`** as the original until they diverge (K22): a restored copy that exists **next to** the live database is not a thing the restore makes (the first version only replaces in place or builds an empty cluster, and a table restore carries no chain), so no two live ledgers share an identity; the guide warns against restoring the same backup twice into two live clusters.
- **What a verification restore does with the ledger** (12): it reads the registry and `ledger_verify` on the scratch's database **with the digest of the chain at the backup's time from the catalogue object** (8.1 stores, per backup, the chain digests that the leader had published at the backup's start; these are written by a step of `backup.run` through the existing publication readers), so a verification proves **the backup contains the chain it should** and not only that the chain is internally consistent. **[Needs verification]**
  against the verifier's inputs (`ledger_verify_recorded`, the digest format) in step 16 of the build.
- **What is recorded of the restore itself**: the audit log (`restoreCluster`, `restoreInstance`, `restoreTable`, `restoreDatabase`, with the point, the group list, the digest of the plan and **the actor**), the task, the report; and the ledger's own signed events (`epoch-closed`, `restore-acknowledged`) when the administrator acknowledges.

## 17. Encryption and the key (B-e)

- **What is encrypted**: every object of the repository (segments, backup files, manifests, catalogue objects, control files) when the repository's `encryption.mode` is not `none`; the identity file is **not** (it must be readable first) and holds nothing secret. A repository is created with its mode and **cannot change it afterwards** (all the objects of a repository are of one format, so it is not converted in place;
  a repository's mode is part of its identity): a new repository is a new full backup.
- **Authenticity and binding.** Every encrypted object is sealed with AES-256-GCM whose **associated data names the repository id, the object's path and, for a backup file, the backup label**, and a streamed object is framed in **authenticated chunks with an authenticated final chunk**, so that an object swapped from elsewhere in the repository or a truncated stream **fails to open** (the credential file of K16 binds only its own name; this is stronger). **A repository with `encryption.mode = none` has no authenticity at all**: the checksums beside the data are integrity against accidents and prove nothing against anyone who can write to the bucket or share, who can substitute WAL or backup files, and replay of crafted WAL is write access to the data directory with the server's code; the console says so in one sentence and **the creation dialog's default is `shared-key`**; `none` is allowed (B-o, decided) behind a plain warning in the console and the audit log, and the default of the dialog is `shared-key`.
- **The recovery sheet is checked.** A verification restore proves the key that **the servers hold**, not that the **printed sheet** is right (a typo, a sheet from before a rotation, the wrong repository), and after the loss of the cluster the sheet is the only copy. So there is an operation **"check the key sheet"** (`POST /backup/repositories/{id}/check-key`, `kingres_ops`, the administrator types or uploads the key as written on the sheet; the product decrypts the repository's identity canary and one segment and answers yes or no, and stores nothing of the key): the creation dialog requires it before the repository is accepted, and the alert `keySheetUnchecked` (warning) repeats every `alerts.keySheetDays` (default 90) until it has been done again.
- **Modes**: `none` (allowed, B-o, with the console's warning and the rules of 10.5: the control files that hold secrets are not included); `shared-key`: AES-256 with a key that every server holds (the key is generated by the leader at the repository's creation and distributed with the credentials, 8.5, **sealed per server**), the same seal and the same bound as the credentials; `public-key`: each object is
  sealed with a data key that is encrypted to an administrator's **public** key; the servers hold only the public key, the **private key is held by the administrator** (a file or a hardware token), and a restore asks for it. Under `public-key` no server can read its own repository, which is the property that protects a backup from a stolen server, and the price is that **a lost private key is a lost backup**.
- **Who holds the key is the owner's decision (B-e, decided: both are offered)**: (1) **the cluster holds it** (`shared-key`, **the default** of the creation dialog): simple, restorable by the product, **lost with the cluster unless the administrator keeps the recovery sheet** that the console shows **once** at the creation (the key as text, the cluster id, the repository) and that the guide tells the administrator to print and keep in a safe; (2) **the administrator holds it** (`public-key`, available because the engine is native): safest against theft, unrecoverable
  if lost; (3) a key manager (KMS/Vault) is **not** in the first version and is a later addition. The console's creation dialog says what each choice means in one sentence each, and asks for an acknowledgement that the sheet was saved (for `public-key`: that the private key is kept). **The cost of offering both:** two paths to build and test (the object format of `shared-key` and of `public-key`, the restore that asks for the private key). **A restore into an empty cluster always asks for the key** (13.7), and **a verification restore uses the cluster's key** (it is how an unverifiable-because-the-key-is-lost repository is found before the disaster; under `public-key` the verification asks for the private key from the administrator who starts it).
- **Rotation**: a key is **not rotated in place**; a new repository (a new key) takes over at the next full backup, and the old one is kept for retention and then retired (`backup_repository.state = retired`, never deleted by the feature without a typed act).
- **In flight**: every connection to S3 is TLS (8.6); the internal API is mutual TLS; credentials and keys are in no log, no audit detail, no alert text and no task input (R8: the types print as placeholders).
- **At rest on the servers**: the credential files and the shared key are sealed under the per-server `backup.key` (8.5): a **copy of the file** is not the secret, the **service user** can read both, which is the stated bound.

## 18. REST contract draft

To be moved into `kingres/api/openapi.yaml` as the first build step (section 28) as **one additive revision 0.x.0 (taken at merge)**: no existing path, schema, enum member or response changes meaning; the closed enums `TaskKind`, `AlertKind` and `AuditAction` get new members at
their ends. Tag: `Backup` (new). Conventions of the existing contract: base path `/api/v1`; lists are objects with `items` and `nextCursor`; errors are `application/problem+json` with `Problem` and a `code`; an operation that starts a task answers 202 with `Location` and a `Task`; every
operation lists 401, 403, 405, 422 and 503, 400 when it has a body or query and 409 when it can conflict; every operation has `operationId`, `summary`, `description`, `tags` and `x-required-role` (enforced by `check-contract.mjs`). While the feature is off every operation except the reads of
the overview and the settings answers 409 `backup_disabled` (R1).

### Operations

| Method and path | operationId | Role | Answer | Notes |
|---|---|---|---|---|
| `GET /backup` | `getBackupOverview` | readonly | 200 `BackupOverview` | Works while off: `{enabled: false}` only; otherwise state, repositories, archive summary, last backup, **last verified backup**, next scheduled runs, `restartPending` instances, open restores |
| `GET /backup/settings` | `getBackupSettings` | readonly | 200 `BackupSettings` | Section 7, with per-server overrides |
| `PATCH /backup/settings` | `updateBackupSettings` | admin | 200 `BackupSettings` | Partial; 400 with pointers; 422 `backup_setting_conflict` |
| `PUT /backup/servers/{serverId}/settings` | `setServerBackupSettings` | admin | 200 | Rate, parallelism, scratch memory and reserve; `null` removes |
| `GET /backup/servers` | `listBackupServers` | readonly | 200 `BackupServerPage` | Per server: helper present and version, credential generation per repository, free space of the scratch place, scratch in use, `archiveState` per instance |
| `POST /backup/enable` | `enableBackup` | admin | 202 `Task` (`backup.enable`) | Body `{repositoryId?, acknowledgeReload: true, restorePointSchedule, walDevicePolicy?}`, where `restorePointSchedule` is **required** (`{mode: "aroundBackupsOnly"}` or `{mode: "interval", everyMinutes}`; R-P22-1) and `walDevicePolicy` is required for every server whose WAL is on the shared device (R-P22-3); 400 without the first, 409 `wal_device_choice_required` without the second; 409 `server_requirement_missing` (a server lacks the helper), 409 `operation_in_progress`; the response lists the **effects** (R2) and that **a restart is offered, not taken** |
| `POST /backup/disable` | `disableBackup` | admin | 202 `Task` | Body `{confirm: "disable", acknowledgeChainBreak: true}`; section 9.6 |
| `GET /backup/repositories` | `listBackupRepositories` | readonly | 200 `BackupRepositoryPage` | No secret; state, last probe per server, credential generation and fingerprint (short, salted), encryption mode and key id |
| `POST /backup/repositories` | `createBackupRepository` | admin | 201 `BackupRepository` | Body `{name, kind, config, encryption: {mode}, acknowledgePlainDirectory?, acknowledgeInsecureTransport?}`; 409 `repository_belongs_to_another_cluster`, `repository_on_data_disk` (unless acknowledged); state `new` until probed |
| `PUT /backup/repositories/{repositoryId}/credentials` | `setBackupRepositoryCredentials` | admin | 202 `Task` (`backup.repository.credentials`) | **Write-only** body `{accessKeyId, secretAccessKey, sessionToken?}`; the answer has no secret; 409 `older_generation`; the secret is sealed and sent to every server (8.5) |
| `GET /backup/repositories/{repositoryId}` | `getBackupRepository` | readonly | 200 | 404 |
| `PATCH /backup/repositories/{repositoryId}` | `updateBackupRepository` | admin | 200 | Name, config fields that may change (endpoint, prefix are **not** changeable once a lineage uses it: 409 `repository_in_use`) |
| `POST /backup/repositories/{repositoryId}/probe` | `probeBackupRepository` | ops | 202 `Task` (`backup.repository.probe`) | Section 8.2 |
| `DELETE /backup/repositories/{repositoryId}` | `retireBackupRepository` | admin | 204 | Body `{confirm: <name>}`; marks `retired`, **deletes nothing in the store**; 409 `repository_in_use` while a schedule or a lineage points at it and it is not retired by `retired: true` first |
| `GET /backup/repositories/{repositoryId}/retention` / `PUT` | `getBackupRetention`, `setBackupRetention` | readonly / admin | 200 | Section 11.3 |
| `POST /backup/repositories/{repositoryId}/expire` | `expireBackups` | admin | 202 `Task` | `dryRun` query; 409 `catalogue_stale` after one rebuild |
| `GET /backup/archive` | `getBackupArchive` | readonly | 200 `BackupArchiveState` | Per lineage and per instance: mode, last archived segment and time, waiting count, last failure (redacted), `restartPending`, the lag against the thresholds |
| `POST /backup/archive/abandon` | `abandonBackupArchive` | admin | 202 `Task` | Body `{groupId, confirm: "abandon", reason}`; section 9.5 |
| `POST /backup/repositories/{repositoryId}/check-key` | `checkBackupKey` | ops | 200 | Body `{key}` as written on the recovery sheet (write-only, never stored or logged); decrypts the identity canary and one segment; 422 `key_check_failed` (17) |
| `GET /backup/lineages` | `listBackupLineages` | readonly | 200 `BackupLineagePage` | Group, system identifier, timelines, state |
| `GET /backup/backups` | `listBackups` | readonly | 200 `BackupPage` | Filters `lineageId`, `groupId`, `state`, `kind`, `repositoryId`; with the chain (`parentLabel`), sizes, WAL range, source role, verification |
| `GET /backup/backups/{backupId}` | `getBackup` | readonly | 200 | 404 |
| `POST /backup/runs` | `startBackupRun` | ops | 202 `Task` | Body `{kind: full|incremental, repositoryId?, groups?, source?, fallbackToFull?}`; 409 `operation_in_progress`, `repository_unreachable`, `archive_not_ready` (a group's archive is waiting for the restart); the run takes a restore point before and after (11.2) |
| `GET /backup/runs`, `GET /backup/runs/{runId}` | `listBackupRuns`, `getBackupRun` | readonly | 200 | Items per group, control-file report (included, left out, why) |
| `POST /backup/restore-points` | `createRestorePoint` | ops | 202 `Task` | Body `{label?}`; 409 `moves_switching` (waited and gave up), `operation_in_progress`; the first REST use of `kingres.create_restore_point` (K19) |
| `GET /backup/restore-points`, `GET /backup/restore-points/{id}` | `listRestorePoints`, `getRestorePoint` | readonly | 200 | Groups and LSNs, moves at the point, WAL arrival, preceding verified backup |
| `GET /backup/schedules`, `POST /backup/schedules`, `GET/PUT/DELETE /backup/schedules/{scheduleId}` | `listBackupSchedules`, `createBackupSchedule`, `getBackupSchedule`, `updateBackupSchedule`, `deleteBackupSchedule` | readonly / admin | 200/201/204 | Kinds `full`, `incremental`, `restorePoint`, `expire`; cron with time zone; 422 `schedule_interval_too_short` |
| `POST /backup/backups/{backupId}/verify` | `verifyBackup` | ops | 202 `Task` | Body `{level: repository|restore|full}`; 409 `scratch_no_room` (no server has room: the answer names the sizes) |
| `GET /backup/verifications` | `listBackupVerifications` | readonly | 200 | |
| `POST /backup/restores/plan` | `planRestore` | ops | 200 `RestorePlan` | Body `{kind, target, ...}`; **a read**: asks the repository and the servers, changes nothing; the plan has a digest; 409 `archive_gap`, `topology_changed`, 422 `target_not_allowed` (R6) |
| `POST /backup/restores` | `startRestore` | **ops for a table or database restore, admin for a cluster or instance restore** (a table or database restore also needs a database role, 15.1) | 202 `Task` | Body `{planDigest, confirm, acknowledge..., endTransfers?}` per kind; 409 `plan_stale`, `topology_changed`, `restore_in_progress`, `operation_in_progress`, `new_name_exists`, `scratch_no_room`; **cluster and instance** need the typed confirmation of 13.2 and 14 |
| `GET /backup/restores`, `GET /backup/restores/{restoreId}` | `listRestores`, `getRestore` | readonly | 200 | The report; during a cluster restore read through the journal (13.3) |
| `POST /backup/restores/{restoreId}/resume` / `rollback` / `takeover` / `cleanup` | `resumeRestore`, `rollbackRestore`, `takeOverRestore`, `cleanupRestore` | admin | 202 | Typed; `rollback` only while 13.2's rule allows; `cleanup` removes the kept old data directories |
| `POST /backup/catalog/rebuild` | `rebuildBackupCatalog` | admin | 202 `Task` | Rebuilds the caches of 6.1 from the repository |
| `POST /setup/restore-from-repository/check` | `checkSetupRepository` | setup token | 200 | Body: the repository and its credentials and key; returns the identity, the restore points and backups (13.7); nothing is stored |
| (restart) | existing `POST /config/restarts` (`restartPendingInstances`) | as now | | The card of 9.3 starts it with the instances that wait for the archive restart; no new operation |
| (ledger) | existing `acknowledgeLedgerDivergence` | as now | | Section 16 |

### Schemas (in brief)

- `BackupSettings`: the document of section 7. `BackupOverview`: `{enabled, paused, repositories: [{id, name, state}], archive: {groups, behind, worst}, lastBackup, lastVerifiedBackup, nextRuns: [...], restartPending: [{serverId, instanceId, role, groupId}], restores: [...]}`.
- `BackupRepository`: `{id, name, kind, config, encryption: {mode, keyId}, credentials: {generation, fingerprint, servers: [{serverId, state: ok|missing|older}]}, identity, state, stateDetail, lastProbe: {at, servers: [{serverId, steps: [{name, ok, millis, error?}], writeMegabytesPerSecond, readMegabytesPerSecond}]}, warnings: [string]}`. **No field holds a secret or a key.**
- `BackupArchiveState`: `{lineages: [{groupId, state, timeline, instances: [{instanceId, serverId, role, mode: off|waitingForRestart|hold|active, lastArchivedWal, lastArchivedAt, waiting, lastFailure|null, walDiskFreeBytes}]}]}`.
- `Backup`: `{id, runId, groupId, label, kind, parentLabel, pgMajor, sourceInstance, sourceRole, startLsn, endLsn, timeline, sizeBytes, storedBytes, files, state, failure|null, verifiedAt|null, restorable: {toEnd: bool, restorePoints: [string]}}`.
- `RestorePoint`: `{id, name, takenAt, trigger, mapVersion, nodes: [{nodeId, groupId, restoreLsn, timeline, walArrived}], moves: [{id, phase}], prepared: {total, byNode}, precedingVerifiedBackup|null}`.
- `RestorePlan`: `{digest, kind, target, groups: [{groupId, backups: [label], walRange, archiveComplete, bytes, estimatedSeconds, estimateInputs}], servers: [{serverId, diskNeededBytes, diskFreeBytes, memoryMegabytes}], loses: {hoursAfterPoint}, rewinds: {ledgerChains: [{database, groupId, publishedBlocks, restoredBlocks}]}, reissues: {sequences: bool}, confirmations: [string], refusals: [{code, text}]}`.
- `Restore`: `{id, taskId, kind, target, state, steps, report: {restoredAt, restorePoint, lost, sequencesRaised, preparedResolved: {committed, rolledBack, left}, movesResolved, ledgerOpen: [...], oldDirectories: [{serverId, path, bytes}]}}`.

### Problem codes added (all additive)

`backup_disabled` (409), `backup_paused` (409), `backup_setting_conflict` (422), `repository_belongs_to_another_cluster` (409), `repository_unreachable` (409), `repository_not_shared` (409), `repository_owner_mismatch` (409), `repository_nfs_unsafe` (409),
`repository_on_data_disk` (409), `repository_in_use` (409), `older_generation` (409), `credentials_missing` (409), `archive_not_ready` (409), `archive_gap` (409), `moves_switching` (409), `catalogue_stale` (409), `plan_stale` (409), `restore_in_progress` (409),
`target_not_allowed` (422), `transfer_active` (409), `not_available_in_container` (409), `wal_device_too_small` (409), `wal_device_choice_required` (409), `scratch_no_memory` (409), `engine_major_mismatch` (409), `topology_changed` (409), `new_name_exists` (409), `scratch_no_room` (409), `schedule_interval_too_short` (422), `topology_changed` (409), `key_check_failed` (422). Existing codes reused: `not_found`, `validation_failed`, `operation_in_progress`, `server_requirement_missing`, `unsupported_operation`.

## 19. Internal API

New calls of the mutual-TLS internal API (a block appended to `internal-api.md` and `internalapi.go`, taking turns with the other phases: section 28). Every call is idempotent and carries the **fence** (the task's `Epoch`, K10) so that a call of a run that lost its lease is refused.

| Call | From, to | What it does |
|---|---|---|
| `backup/credentials/put`, `get-generation` | leader to server | Writes a sealed credential file with a generation (8.5); `409 older_generation` |
| `backup/state/put` | leader to server | Writes `<data-dir>/backup/instances/<id>.json` (the helper's state, 9.2) with a rename |
| `backup/managed/apply` | leader to server | Renders the managed block (9.1) for the server's instances, reloads each instance, reports `pending_restart` per instance (read back from `pg_settings`) |
| `backup/probe` | leader to server | The steps of 8.2 for this server and the cross-server markers |
| `backup/archive/inspect` | leader to server | `pg_stat_archiver`, `.ready` count, WAL disk free for the server's primaries (9.4) |
| `backup/instance/run` and `backup/instance/status` | leader to server | Starts and follows `pg_basebackup` for one instance, streaming to the repository, with the rate limit; returns progress, the manifest digest and the label |
| `backup/control/run` | leader to server | The sealed tar of the control files (10.5) |
| `backup/restore/instance` | leader to server | Restores a chain into a directory (13.2 step 6, 15.3) with the recovery settings; progress and cancel |
| `restore/fence/put`, `get`, `delete` | leader to server | The marker and the journal mirror (13.3) |
| `scratch/start`, `status`, `stop`, `read` | leader to server | Starts and stops a scratch instance (15.3) and **streams** a `COPY` of a partition from it to the caller (chunked, back-pressure, the leader's staging reservation grows as the bytes arrive) |
| `backup/archive/abandon` | leader to server | The local exit of 9.5 for the group's instances (what the remote abandon calls) |
| `restore/instance/stop`, `swap`, `start`, `promote` | leader to server | The steps of 13.2 that act on an instance (stop, directory swap, start, promotion), each repeatable |

The leader never receives a secret from a server and a server receives one only in `backup/credentials/put`.

## 20. Tasks

Every task is a `task.Definition` of the engine (K10); **a long step begins with the check of 11.1** (the poll loop never runs it); a step is idempotent unless marked; the subject of each is in 6.4.

| Kind | Steps | Interruptible, cancel, pause | A change of the leader | What a failure leaves |
|---|---|---|---|---|
| `backup.enable` | Check every server (helper, engine, repository ready), write credentials and states, apply the managed block and reload, record `restartPending`, open the card | Cancellable; no step is irreversible | Next leader runs the step again (all idempotent) | Servers with a block and a state file; the card says what is pending; `backup.disable` removes it |
| `backup.disable` | Cancel running tasks, set states `off`, mark chains broken, remove blocks at the next start, record | Cancellable until the states are written | Repeats | A cluster with blocks still present and helper `off` (the residue of 9.6) |
| `backup.repository.credentials` | Seal the credentials, send them to every server with the next generation (8.5), read back the generation of each server | Cancellable | Repeats (the generation makes it idempotent) | Some servers with the new generation, shown as `older`; repeat the call |
| `backup.repository.probe` | Per server, the steps of 8.2; record; set the state | Cancellable | Repeats | The previous state, with the failing step shown |
| `backup.run` (Dynamic: one step per group, one per server for control files) | Restore point before; for each group: choose the source, `Backup`, wait for the WAL end segment; control files; restore point after; record | `Interruptible` (the child is killed, the partial backup is **aborted and its objects removed by the sweep**); cancel allowed; a failover of the group ends that group's step | The new leader claims it **by the poll loop**, so the first step pauses it and the tick resumes it in a goroutine (11.1); finished groups are not redone (the step records its label) | Complete backups of the groups that finished (usable); a failed group's partial objects removed; the run `partial` |
| `backup.restorepoint` | Preconditions, `create_restore_point` with the budget, record, force the segment switch, wait for the WAL | Cancellable before the call; the barrier falls with the session | Repeats the step (a second point is harmless) | Nothing raised (the barrier falls); a point recorded `failed` |
| `backup.expire` | Plan, check against the listing, delete tail-first, record | Interruptible between deletions | Repeats with a new plan | Extra WAL, never a backup without its WAL (11.3) |
| `backup.verify` | Repository check; scratch restore; checks; remove scratch; record | Interruptible; the scratch is removed on cancel | The first step pauses and the tick resumes it | No live change; a `verify_failed` backup or none |
| `backup.catalog.rebuild` | List the repository, read the catalogue objects, upsert the caches | Cancellable | Repeats | A partly rebuilt cache (it is only a cache) |
| `backup.archive.abandon` | Set the state `off` on the group's servers, reload, mark the lineage | Not cancellable after the states are written (`Committed`) | Repeats | Chain marked broken |
| `backup.restore.cluster` | Section 13.2, 17 steps plus 16a and 16b, **journalled**, `Committed` from step 5 | Cancel until step 4; after it the task **pauses** and the console offers resume or rollback | **Continues from the journal** (13.3); the task is announced with `ReserveID` and recorded in the restored system database | The kept old directories and the paused task with the exact step; never a half-swapped directory |
| `backup.restore.instance` | Section 14 | Same | Same | Same, for one group |
| `backup.restore.table`, `backup.restore.database` | Plan, scratch restores (map group then each group), read, stage, import under a private name, rename, remove scratch, report | `Interruptible`; cancel removes scratch and drops the private object | Pauses and resumes (11.1); a scratch is re-made | The private object dropped (`OnFail`), the scratch removed; **nothing of the live cluster changed** except the new name when the rename step ran |
| `backup.restore.cleanup` | Removes the kept old directories on each server | Cancellable | Repeats | Some directories left (listed) |

**The guard of the task engine for one subject** (K9) means one restore at a time, and one backup run at a time; a verification of one backup is one task; there is no task with a subject that an operator needs for another purpose (a failover's `server/<id>`).

## 21. Console

A page **Backup** (`BackupPage.vue`, a route and a navigation entry, cards as components so that other phases' edits of shared pages stay one line each, section 28), with tabs; every tab has an **off state** (the feature is off: one sentence, the switch, and what switching on does, as the dialog of R2), an **error state** (the API answer shown with its code) and an **empty state** (what to do first).

1. **Overview**: the switch (its dialog asks, besides the effects of R2, **the restore points the site wants** with the recovery point and the pauses a day of each choice, R-P22-1, and, for each server whose WAL is on the shared device, **the exit level or the typed acknowledgement**, R-P22-3); the **last verified backup** (not only the last backup; "none" is shown as plain information while no verification has been asked for, and its age is shown in red only when `alerts.noVerifiedBackupDays` is set and exceeded, B-i); the archive's worst lag; the next scheduled runs; the card **"Archiving needs a restart of N instances"** (9.3) with the downtime of each, the order and the button that starts `config.restart` for exactly them (with the acknowledgement);
   open restores; open ledger acknowledgements after a restore.
2. **Repositories**: create (kind, endpoint or path, prefix, encryption mode with the one-sentence meaning of each, the recovery sheet shown **once**), credentials (a write-only form, `set on 4 of 4 servers, generation 3`), probe with per-server steps and throughput, warnings (on the data disk, NFS version, not shared, owner mismatch), retire (typed), and **"check the key sheet"** (the administrator pastes the key from the printed sheet; required at creation; the alert `keySheetUnchecked` links to it). Nothing shows a secret.
3. **Archive**: per group and instance, the mode, the last segment and time, the waiting count, the lag against the thresholds, a failure with its redacted text; the **abandon** action (typed).
4. **Backups**: the list per group with the chain drawn (full and its incrementals), sizes and ratio, source (primary or standby), WAL range, state, **verified** badge, a "verify now" and "restore from here"; a run dialog (kind, groups, source, repository, fallback).
5. **Restore points and schedules**: the points (time, groups, moves in progress, WAL arrival, preceding verified backup) with "create now"; schedules (cron with time zone and the validated minimum; a schedule of restore points can be added, changed and removed here after the feature is switched on, B-f, and none exists by default), retention per repository with a **dry run** that shows what would be deleted and why.
6. **Restore**: the **assistant**: choose what (cluster, one group, a database, a table), the target (a restore point list; a time field only where the planner allows it, with the reason where it does not), the destination (new name), the **plan** (per group backups, WAL proof, disk and memory per server, estimate **with its inputs**, what is lost, rewound and re-issued, the refusals), the confirmations (typed words and the booleans), then **progress** with the steps of 13.2, the pause
   or failure with the choices, and the **report**. A cluster restore shows a banner on every page while it runs (the fence: failovers and server operations are refused, with the reason).
7. **Verification**: the history, the scratch use, the failures, and the "verify now" action, which is the only way a verification starts (B-i).
8. **Settings**: section 7, with the per-server overrides.

Other pages: the Servers page shows `archiveState` per instance and the helper version; the Dashboard gets the alerts of section 23; the Ledger page links the open acknowledgements after a restore. The web tests (component tests and one end-to-end flow against the fake backend) cover every state above.

## 22. kingres-cli

A new file `internal/cli/commands_backup.go` (the registry gets one line, section 28), each command a thin call of an operation (names are the operationIds), `--json`, `--wait` for tasks, **no command prints a secret and the credential commands read the secret from a file or a pipe (`--secret-file`, `--stdin`), never from an argument**:

`backup status | enable | disable | settings get|set | servers` ; `backup repository list|create|show|credentials set|check-key (the key from a file or stdin)|probe|retention get|set|expire [--dry-run]|retire` ; `backup archive status [--local]|abandon [--local --instance N]` ; `backup lineage list` ; `backup list|show` ; `backup run --kind full|incremental [--groups ...] [--source ...]` ;
`backup restore-point create|list|show` ; `backup schedule list|create|update|delete` ; `backup verify BACKUP [--level ...]` ; `backup restore plan|cluster|instance|database|table|resume|rollback|takeover|cleanup` (the commands that execute take the typed words as flags and print the plan digest) ; `backup catalog rebuild`.

Tests: the existing table of command tests (request shape, exit codes, JSON output, the redaction canary of R8 over the output); documentation: the CLI reference and the guide chapter; packaging: the shell completion lists, the man page where the packages ship one, and the verifier package test that lists the commands (the lesson of `test-verifier-package.sh`'s staged tree).

## 23. Alerts, metrics, audit, roles

### Alerts (new `AlertKind` members; one open alert per kind and subject)

`backupRepositoryUnreachable` (critical; subject `repository:<id>`, the server), `backupCredentialsMissing` (warning; the server), `archiveBehind` (warning), `archiveBehindCritical` (critical), `archiveFailing` (warning, then critical with the failed count), `archiveWalDiskLow` (critical), `backupFailed` (warning; critical after two in a row),
`backupOverdue` (warning: no complete backup within the schedule's period and a half), `noVerifiedBackup` (warning; **off by default**, B-i: raised only when `alerts.noVerifiedBackupDays` is set above 0), `backupVerificationFailed` (critical), `restorePointFailing` (warning), `repositoryFull` (critical), `repositoryOnDataDisk` (warning), `backupRestartPending` (info: archiving waits for the restart), `restoreNeedsAttention` (critical: a committed restore is paused), `restoreRunning` (info), `archiveStuck` (warning), `summarizerBehind` (warning), `summarizerBehindCritical` (critical), `summarizerOnStandby` (warning), `summarizerStopped` (critical), `archiveAbandoned` (critical), `keySheetUnchecked` (warning).

### Metrics (Prometheus text of `kingresd`, registered when the service starts **only while on**, so absent while off)

`kingres_backup_last_complete_timestamp_seconds{group}`, `kingres_backup_last_verified_timestamp_seconds{group}` (absent until a verification has run), `kingres_backup_archive_behind_segments{group}`, `kingres_backup_archive_last_success_timestamp_seconds{group}`, `kingres_backup_bytes{repository,kind}`, `kingres_backup_runs_failed_total`, `kingres_backup_restore_point_age_seconds`, `kingres_backup_scratch_bytes{server}`.

### Audit (closed `AuditAction` members)

`enableBackup`, `disableBackup`, `updateBackupSettings`, `createBackupRepository`, `updateBackupRepository`, `setBackupRepositoryCredentials`, `probeBackupRepository`, `retireBackupRepository`, `abandonBackupArchive`, `startBackupRun`, `createRestorePoint`, `expireBackups`, `verifyBackup`, `planRestore`, `restoreCluster`, `restoreInstance`, `restoreDatabase`, `restoreTable`, `resumeRestore`,
`rollbackRestore`, `takeOverRestore`, `cleanupRestore`, `createBackupSchedule`, `updateBackupSchedule`, `deleteBackupSchedule`, `setBackupRetention`, `rebuildBackupCatalog`, `setServerBackupSettings`, `checkSetupRepository`, `checkBackupKey`, `abandonBackupArchiveLocal`. A denied or failed call is audited too; `details` never hold a secret, a key, a statement or a row.

### Roles

`kingres_readonly`: every `GET`. `kingres_ops`: run a backup, create a restore point, verify, check the key sheet, probe, plan a restore, restore a table or a database (also needs a database role, 15.1). `kingres_admin`: expire (dry run and real: it deletes backups and WAL for good; review L8), enable, disable, settings, repositories and credentials, retention, schedules, abandon, restore of a cluster or an instance, resume, rollback, take over, cleanup, catalogue rebuild, and the setup's restore from a repository.

## 24. Upgrade and mixed versions

- **From the previous release**: nothing changes until the feature is switched on. The migrations are additive tables and **one new trigger function of their own** (the exclusions, 6.3; no shared trigger function is replaced); the contract is additive; the package adds the helper `kingres-backup` and changes no existing file or line of the unit (R14).
- **Mixed versions**: `enableBackup` is refused (`server_requirement_missing`) while any server lacks the helper or runs another package set; the existing alert for a server whose package set differs (ADR 0045's) covers the case after the switch. A server that
  **joins** after the switch gets the credentials and the state files before its first instance is started (9.1) or it is refused with the same code.
- **A major upgrade of PostgreSQL** (`pg_upgrade`): `pg_upgrade` builds a new cluster with `initdb`, which is expected to give it **a new system identifier** (**[Needs verification]** T24), and the **WAL and the timeline history of one major are not usable by another** whatever the identifier: an upgrade ends a lineage (`chain_broken`) and the first backup after it is a new full on a new lineage;
  the restore of a backup of the **old major** needs the **old major's binaries**, which the package of the new major does not carry (it ships one major, K30): the guide says that a backup is restored by the major that made it, and the console shows the major of each backup. This is the largest compatibility limit of the feature and is stated, not hidden; **a major upgrade between PostgreSQL majors is not designed yet** ([ADR 0023](../adr/0023-one-extension-source-for-several-majors.md) says it stays so), so there is no step in this tree to gate, and a hand-made `pg_upgrade` cannot be refused. What this phase does is the per-backup major in the console and the plan refusal `engine_major_mismatch`. **A requirement on the future major-upgrade design**, kept out of this contract and test list until then: its "finish" step must come after a state in which backups are allowed (backup tasks are refused while an upgrade is unfinished, R7) and a complete backup of the new major exists or the administrator acknowledges its absence, because the old package may be removed and a backup of the old major is then unrestorable; 
- **Extension updates**: the control plane already takes a restore point before an extension update (K19); with the feature on that point is the one this design records, and the update waits for it (a bounded wait), not holding up the update when it fails. A restore point is taken for an update only when no upgrade of phase 19 is unfinished (the exclusion of 6.3).
- **After a failed upgrade (phase 19).** Phase 19 has no rollback in 0.3.0; its stop state is the answer, and from 0.4.0 the exit is **a restore of the cluster from a backup taken before the upgrade began** (a backup is refused while an upgrade is in `mixed`, 6.3, so every backup is from before). (a) `backup.restore.cluster` is **allowed in the stop state**, with the typed confirmation **naming the upgrade** (its id) in addition to 13.2's, and it **clears `cluster_upgrade_state`** in the restored system database (step 11), because the restored state is `none`; (b) the servers whose binaries were already upgraded run **newer binaries than the data**: the new `kingresd` migrates the system database at start and the extensions are updated by the usual path after the restore (the same case as restoring a backup of a **previous release**, which is supported; a backup of an **older major** is not, above); (c) the restore does **not** touch an unfinished upgrade's records beyond that: the plan lists them, and "ends the upgrade" is part of the typed confirmation. **Owner decision R-INT-2:** release 0.3.0 ships the console upgrade of phase 19 with a backup that the administrator confirms exists and is restorable (this phase does not exist yet); from this phase's release the managed backup is the recovery path described here, and phase 19's preflight may then read the catalogue of this phase ("a complete backup of every group exists, and its age") in addition to the administrator's word. This design relies on phase 19 saying that its stop state allows this one task and refusing the rest; the guide's chapter on upgrades and the one on backups name each other.
- **In a container (phase 21).** See 24a.

### 24a In a container (a cluster formed by the operator of phase 21)

Phase 21 ships before this phase. What this phase does and refuses where `orchestrator: kubernetes` (the setting that phase 21 reports through the server's info):
- **Not available, with the reason, never a button that cannot succeed** (409 `not_available_in_container`): the **restore of a cluster and of an instance** (13, 14) and the **empty-cluster destination**. The cluster restore restarts every `kingresd` "by the unit" and relies on the instances surviving that, which is true under the unit's `KillMode=process` and false in the image, where the entry point stops the instances when `kingresd` exits; and the same-address rule (B-g) cannot hold in pods whose addresses change at every recreation. In a pod the recovery from the loss of a cluster is the operator's restore procedure (a later increment of phase 21), and this design says so in the console.
- **Available**: repositories of kind S3 (the chart adds the **egress** to the endpoint and the CA, K16's egress guard still applies), **backups, the archive, restore points, verification, and the restore of a database and of a table** (loopback scratch instances need no port from outside the pod). A **directory repository** is a volume the chart mounts into **every** pod at the same path below the data directory (a ReadWriteMany claim); the probe of 8.3 checks it from every pod.
- **What the chart must add** (written for phase 21): the image carries `kingres-backup` and the PostgreSQL binaries that this phase uses (`pg_basebackup`, `pg_combinebackup`, `pg_verifybackup`, `pg_waldump`); the **claim's allowance** for a scratch restore (the formula of 13.1 with O = 0, which phase 21's sizing "headroom for WAL, logs, a base backup and a rebuild" does not include); and the **memory** of a scratch (15.3).
- The managed block, `archive_mode = always` and its one restart behave as on a host (an instance restart in a pod is the operator's, offered by the same card).

## 25. Failure modes

| # | What fails | What happens | What it leaves | Where it is tested |
|---|---|---|---|---|
| 1 | The repository is unreachable while the archive runs | The helper exits 1; PostgreSQL keeps the segment and retries; the alerts of 9.4 rise at the thresholds; **nothing is discarded and nothing is abandoned by itself** (R4) | WAL piling in `pg_wal` (bounded by the disk: B-k); no gap in the archive | `TestPushConfirmsBeforeSuccess`, the archive fault test |
| 2 | The repository is unreachable at the start of a backup | The run is refused (`repository_unreachable`) before anything starts | Nothing | R10 test |
| 3 | The WAL disk fills because the archive is behind | PostgreSQL stops accepting writes on that instance (a full `pg_wal` is a PANIC); the critical alert and the server's own local alarm rose at 40 percent and the warnings before; the exits are a repaired repository, the **local abandon that needs no system database** (9.5) and the optional automatic abandon (B-k) | A broken chain after an abandon, recorded in the journal | `TestAbandonWithSystemDatabaseDown` |
| 4 | A failover happens while a backup of that group runs | The group's step ends `instance_role_changed` when its source was the demoted primary; the backup of a standby that stays a standby goes on; the failover is never delayed (R7) | A partial backup's objects removed by the sweep | `TestBackupGivesWay` |
| 5 | An incremental backup of a standby fails for lack of a restartpoint (P5) | Retried from the primary, recorded | A complete incremental from the primary | Cluster test |
| 6 | A WAL summary is missing (P2, P3) | The incremental fails with the server's message; with `fallbackToFull` a full is taken and recorded | A full | Cluster test with `summarize_wal` switched off and on |
| 7 | kingresd is killed during a backup | The child of the engine ends with it or is found by the next run; the objects without a `complete` marker are removed by the sweep; the task is claimed by the next leader and pauses itself then is resumed (11.1) | Complete backups of finished groups | Crash test at every step |
| 8 | The manager leader changes during a run | The first step of the next claim pauses the task, the tick resumes it in a goroutine of its own; finished groups are not redone | Nothing lost | `TestLeaderChangeDoesNotRunInTheLoop` |
| 9 | Two clusters point at one repository | The second is refused at the first write (R5) | Nothing written | `TestRepositoryIdentity` |
| 10 | The barrier of a restore point times out | No point is recorded, the barrier falls with the session (K18), the next tick tries again; three failures raise `restorePointFailing` | Nothing raised | Cluster test with a node that does not answer |
| 11 | A restore point is due while a bucket move is in its switch | It waits, then ends `skipped` with `moves_switching`; the move is not touched | Nothing | `TestRestorePointWaitsForSwitch` |
| 12 | A plan finds a hole in the archive | The plan refuses with `archive_gap` naming the group, segment and timeline, and offers the newest point that has no hole | Nothing | Planner test with a deleted segment |
| 13 | The scratch place is full | The step fails, the scratch is removed (`OnFail`), the table or database restore ends `failed` with `scratch_no_room`; **the live cluster is unchanged** (R3) | Nothing | Cluster test with a small file system |
| 14 | A scratch instance never reaches the target (WAL missing or corrupt) | A timeout derived from the WAL size ends the step; the scratch's log (redacted) is in the task detail | Nothing | Test with a truncated segment |
| 15 | The executor of a cluster restore dies | kingresd restarts and **continues from the journal** (13.3); a lost server is replaced by `takeover` | The kept old directories, the paused or running task | `TestRestoreJournalSurvivesRestart` at every step |
| 16 | A cluster restore fails after step 5 | The task is **paused** (`Committed`), not failed; the old directories are intact; the console offers resume, or rollback until step 9 promoted a group | The exact step is in the report | Fault tests at every step on both majors |
| 17 | A group does not stop at its `restore_lsn` (a wrong target) | Step 8 fails naming the group before any group is promoted; the old directories are intact | Nothing promoted | Test with a wrong name |
| 18 | `resume_bucket_moves()` cannot handle a move whose slot is gone | The restore refuses at the **plan** a point with a move in `copying` to `switching` (13.5) and offers the next older point; if it was already running, step 12 pauses with the move's id | The paused task | T18 |
| 19 | The map group does not claim itself | Step 10 repeats `promote_node` until `already`; a timeout pauses the task | Paused | `t/053`-style test |
| 20 | A standby cannot be rebuilt after a restore | The group has no standby until it is; the step repeats, the alert for a group without a standby (existing) shows | A group without redundancy, stated | Test |
| 21 | The key of an encrypted repository is lost | The repository is **unreadable**; nothing can fix it (17); a verification restore found it earlier if it ever ran | A lost backup; this is why the sheet and B-e exist | Verification test with a wrong key |
| 22 | A verification fails | `verify_failed`, `backupVerificationFailed`, the backup is kept, the next backup is a full | Evidence kept | R11 test |
| 23 | Retention would delete something a kept thing needs | The plan is proved against the listing and refused (`catalogue_stale`) or never contains it (R11) | Nothing deleted | Property test |
| 24 | The repository is full | New backups are refused (`repositoryFull`); the archive is **not** refused (B-k) | Possibly a full disk of the repository | Test |
| 25 | An NFS share is mounted `soft`, version 3, or on some servers only | The probe refuses with the reason (8.3) | Nothing written | T21 |
| 26 | The restart for `archive_mode` was never done | `archiveState: waitingForRestart` stays; `startBackupRun` answers `archive_not_ready`; the alert `backupRestartPending` (info) | Nothing | `TestRunRefusedUntilArchiveActive` |
| 27 | A backup of the old major is to be restored by the new major | The plan refuses (`engine_major_mismatch` in the refusals): the backup's PostgreSQL major is recorded and the package carries one (24) | Nothing | Planner test |
| 28 | A table to restore exists under the new name | Refused at the plan (`new_name_exists`) and again at the final step (R12) | Nothing | `TestNewNameOnly` |
| 29 | A restored cluster's ledger acknowledgements are not made | The chains stay `diverged` and `ledgerChainDiverged` stays open; nothing signs the diverged logs (K23) | Alerts that do not close | `TestRestoreRaisesDivergence` |
| 31 | A server's clock is far from the others | Schedules use the leader's clock; a **time** target is PostgreSQL's own timestamp of the source (the clock of that server); the plan warns when the servers' clock skew (the existing tracker) is above a bound | Nothing | Plan test |
| 32 | The unit's mount namespace does not see a share mounted later | The probe fails on that server; the guide says to mount before the start (8.3, T21) | Nothing | T21 |
| 33 | A recovery fetch meets a transient error (a dropped connection, a 5xx, a refused key, a checksum failure) | The helper exits above 125, PostgreSQL stops the recovery **FATAL**; the restore step fails and the old directories are intact; **it never reads as "no more WAL"** (R19, P14) | Nothing promoted | `TestFetchExitCodes`, T26 |
| 34 | The new timeline's archive after a restore would lack its `.history` file | Prevented: archiving is on and held at promotion and released at step 12; step 16a waits for the history file and the first segment before the restore ends (R20, P15) | None | `TestHistoryFileArchivedAfterRestore` |
| 35 | A failover during an archive outage (the old primary's backlog is held by the standby) | With `always` (B-l) the standby has pushed or holds the segments **as `.ready`** and drains them; there is no `on` mode | No unmarked hole; a hole that nevertheless exists is found by the planner (`archive_gap`) or level 1 of a verification | The failover-during-outage cluster test on both majors |
| 36 | The map group's primary fills its `pg_wal` and the system database is unreachable | The local abandon (9.5) works with no system database; the server's own alarm exists without the leader; the optional automatic abandon acts by itself at its level | A broken chain, recorded in the journal and recovered into the catalogue later | `TestAbandonWithSystemDatabaseDown` |
| 37 | The group's topology changed since the restore point (a failover, a server added or removed) | The plan lists what will be done per group and server or refuses with `topology_changed` (13.1) | Nothing until confirmed | The failover-and-server-add cluster test |
| 38 | A backup on an abandoned timeline branch passes an LSN test | The planner uses the timeline path, not LSNs alone (13.1) | Nothing | The fork test |
| 39 | A restore-time `archive_mode` or command is overridden by a restored `postgresql.auto.conf` | The restore deletes it and step 16a checks `SHOW archive_mode` and `archive_command` against the managed values | None | `TestRestoreChecksArchiveSettings` |
| 40 | The incremental's source instance changed (a failover, a rebuilt standby) | The run takes a **full** backup and says why (10.1) | A full instead of an incremental | Cluster test |
| 41 | A hung `hard` NFS mount | `archiveStuck`; the repository is `unreachable` for `kingresd`'s own probes (8.7); a shutdown of that instance may wait up to `TimeoutStopSec` | A stuck archiver until the mount answers | T21 |
| 42 | A promotion would wait for the WAL summarizer | Prevented: the summarizer is on only in the primary (9.1a); a standby that has it on is reloaded off and alerted; a late or missing summary costs a full backup (R21) | A full backup instead of an incremental | `TestFailoverNotHeldBySummarizer` |
| 43 | The summarizer lags or is stuck and `pg_wal` grows | `summarizerBehind` and `summarizerBehindCritical`; the exit is `summaries off` (9.5, 2a), which breaks the incremental chain only | The next backup of the group is a full one | Cluster test with a paused summarizer |
| 44 | A restore to the end of an archive | Ends at the last complete record in the archive and pauses (P19); a short archive is FATAL | None | `TestRestoreToEndOfArchive` |
| 45 | A restored instance replays a long WAL with `archive_mode = always` | The `hold` helper drains what is already in the repository (P20); `pg_wal` stays at its bound | None | `TestHoldDrainsRestoredSegments` |
| 46 | The end segment of a backup is never archived (`-X none` waits for ever, P22) | The task switches WAL on the primary every `backup.switchWalSeconds`, kills the child at `backup.endSegmentDeadlineSeconds`, the backup is `failed` with `wal_missing` | A failed backup, no leftover | T7 |
| 47 | A directory repository on the data disk fills | The helper refuses pushes below the hard floor (11.3), the same case as an unreachable repository | WAL held in `pg_wal`, the exits of 9.5 | Test |

## 26. Test plan

**Layers.** Unit tests (the engine fakes, the planner, retention, the helper, the sealed files, the redaction canary); pg tests (`pgtest`) for the migrations and the exclusion triggers; cluster tests (`clustertest`, `contracttest`) with real instances; the console's component and end-to-end tests; the CLI's tests; the packaging tests.
**Both majors**: every cluster test runs on 18 and on 19 from the one source (P13 says the interface is the same; the reading of the 19 variant is step 1); a test that differs by major is named so.

**One test for each rule** is named in section 4 (R1 to R21); and the cross-phase tests `TestRestoreBreaksTransfer`, `TestWalDeviceAllowance`, `TestTwoBarrierCallers`, `TestInstanceRestoreHoldsOnlyItsGroup` (a server that dies in another group during an instance restore is failed over). The tests that need more than one line:

- **R1** `TestBackupOffDoesNothing` covers also the managed file (no block), `pg_hba.conf` (no extra line), the process list and the repository (no contact, checked with a listener).
- **R4/R5/R10** the helper against a fake repository with every fault: a lost answer, a half upload, a different content under a known name, a slow repository, a full disk; and against **both** S3 (a fake and one real store) and a directory on a file system that fails renames.
- **R7** a matrix of every kind against every kind (the exclusion triggers' table test of `0046`, extended).
- **R13** a **network capture** (`ss`/`nftables` counters on loopback in a namespace) during the scratch restore of a node that held a bucket move and a subscription, T19.
- **R15/R16** a restore killed at every journal step, with the leader moved at each, and an automatic failover forced during it.
- **Restore tests of every kind on both majors**: cluster in place, cluster into an empty cluster (T23), one group to the end of its WAL, a database, a table of each class (distributed, reference, local, partitioned, ledger, columnar).
- **A restore under a write load** (the requirement of task 11): a multi-node write load with unique keys and a **ledger of acknowledged commits** kept outside the cluster; after a restore to a point, **every acknowledged commit before the point is present, none after it, no key duplicated**; the load includes distributed transactions, a bucket move in each phase, a rebalance, a failover before the point and, for the table restore, writes to the live table during the scratch restore (which must not be disturbed).
- **Fault tests at every step** of every task: a kill of kingresd, a lost server, a full disk, a repository error, a lease loss; each leaves what the failure table says.
- **Console**: every state of section 21, the typed confirmations, the banner during a restore, the recovery sheet shown once. **CLI**: every command, the redaction canary.
- **Packaging**: the unit file is unchanged (R14); the helper is in the package; a Debian and an RPM install, enable, backup and restore on a clean machine.

**The trials of section 3.5 (T3, T4, T6 to T8, T14 to T22, T25 and T26)**, and T23 and T24 defined here are scripts under `kingres/packaging/test` and the cluster tests; T23 is the empty-cluster restore on three fresh machines; T24 is the system identifier and the archive across `pg_upgrade` (24). Nothing runs on a hosted service (the project's rule): all on a developer's machine, which is why the measurements of section 27 say which machine.

## 27. Measurement plan

Numbers decide the defaults and the estimates; none is assumed here. Measured on a stated machine and written into the guide with it:

1. **Archive**: the cost of the helper per segment (process start, compression at each level, upload) and the sustained segments per second, on S3 (a local store and a remote one) and on NFS; the effect of `archive_timeout`.
2. **Backup**: full and incremental throughput against the rate limit, the **stored size ratio** of an incremental after a day of a typical write load (block-level, T6), and the CPU and I/O cost to the source (primary against standby) in a running cluster, measured as the latency of a read-write benchmark with and without a backup.
3. **The restore point barrier**: the stall of distributed commits at 1, 10 and 100 distributed transactions per second, and the frequency at which a cluster of N groups starts to notice it (what an administrator weighs before adding a schedule of restore points, B-f).
4. **Restore time** against size, WAL since the backup, the chain length (the recombination, T20), and the **scratch restore time of a table** against the instance size (`--link`, `--copy-file-range`, the optimisation of T16).
5. **The table load**: the reader, the staging and the import (and the direct loader) in MB/s for a distributed table across 1, 3 and 6 groups.
6. **Verification cost**: the time and disk of a level-2 verification per 100 GB, what the plan shows before an administrator asks for one, B-i.
7. **The default thresholds** of the archive alerts against the disk sizes in use.
8. **The promotion time** of a standby under a heavy write load with the summarizer on at the primary and with it off at the standby (the design) and, as the negative case, on at the standby (what P18 costs), both majors (R21); and the **idle cost** of `always` with `archive_timeout` 300: objects per day per idle group is **one 16 MiB (compressed) object per period from every instance with WAL activity**, that is about 288 a day from the primary and as many from each standby of the group, not 288 for the group (B-m).
The estimate in the plan (13.8) is **replaced by a formula calibrated on these figures** before the first release; until then it uses the probe's throughput and a deliberately conservative replay rate and says so.

## 28. Build order

Each step is a commit set with its own tests; "verified" says how. **Taking turns with other phases** is at the end.

| # | Step | Delivers | Verified by |
|---|---|---|---|
| 1 | **Spikes and the record**: read the 19 variant (P13); run T3, T4, T14, T15, T21 and T23 (the setup given an existing authority) on a developer machine; write the ADR of the repository's identity and layout (the ADR of the engine, B-a, is [ADR 0052](../adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md), already written) | The list of settled facts | The trial logs attached to the ADR |
| 2 | Contract revision 0.x.0, taken at merge (section 18), problem codes, audit, alert and task kinds, the generated types, the CLI skeleton | The contract with fake handlers | `check-contract.mjs`, the contract tests, `schema.d.ts` regenerated |
| 3 | Migrations 6.1 to 6.4 and the exclusion triggers | The tables, `KX-P22-A` to `KX-P22-D` | pg tests of every direction |
| 4 | The engine interface, the helper `kingres-backup` (push and fetch against a fake repository), the sealed credential files and their sync | The helper and the files | Unit tests, R4 and R8 tests, `TestFetchExitCodes`, T26, `TestHoldDrainsRestoredSegments` |
| 5 | Repository clients (directory; S3 on `sigv4`), the identity file, the probe and its tasks | A repository can be created and proven | R5 and R10 tests, T4, T21, a real S3-compatible store |
| 6 | Settings, `backup.enable`/`disable`, the managed block, the hba line, state files, the reload, `pending_restart` | Archiving configured, not active | R1, R2, `TestUnitUnchanged`, K1's refusal still passes, and **the writers test**: `backup.enable`, `memory.apply` (phase 20) and `transfer.failoverslots.apply` (phase 24) run at once on one instance and no typed field of the managed settings is lost (**[Needs verification]** that the instance's lifecycle lock covers the whole read-modify-write) |
| 7 | The archive monitor and alerts, the local abandon and the optional automatic abandon; the restart card through the existing `config.restart`; the first archive end to end | WAL archived on both majors, across a failover | T3, T22, the archive fault tests, `TestAbandonWithSystemDatabaseDown`, `TestFailoverNotHeldBySummarizer`, `TestSummarizerOffOnStandbys`, `TestWalDeviceAllowance` |
| 8 | `backup.run` full: choice of source, the tar stream upload (T25), the child, WAL-end proof, control files, the sweep | A full backup of every group | T7, the crash tests |
| 9 | Incremental, the summaries, the fallback | Incremental backup | T6, T17, the property of chains |
| 10 | `backup.restorepoint`, the scheduler tick, the poll-loop pause pattern, schedules | Restore points and schedules | T18 (the moves), `TestRestorePointWaitsForSwitch`, `TestTwoBarrierCallers`, `TestBarrierGateCap`, the barrier gate of 11.2a, the leader-change tests |
| 11 | Retention and `backup.expire` | Retention | The property test, the dry-run test |
| 12 | The scratch restore (the instance), `TestRestoreDiskFormula`, verification levels 1 and 2, **spike S-R1** (can the export code read the scratch; the reader and the direct loader) | Verified backups | T19, T20, R13's capture test, `TestScratchNeverPromotes`, the verification tests |
| 13 | Restore of a table and a database (the reader, the staging, the import under a private name, the rename) | Table and database restore | The round trip of every table class on both majors, the load test with live writes |
| 14 | Restore of one instance to the end of its WAL | Instance restore | Fault tests, the loss report, `TestShortRecoveryIsFatal`, `TestRestoreToEndOfArchive`, `TestInstanceRestoreHoldsOnlyItsGroup` |
| 15 | Restore of a cluster in place: the journal, the fence, the steps of 13.2, the sequences, the moves | Cluster restore | T8, T18, R15, R16, `TestRestoreBreaksTransfer`, `TestShortRecoveryIsFatal`, `TestRestoreEndsWithFullBackup`, `TestHistoryFileArchivedAfterRestore`, the write-load test, faults at every step |
| 16 | The ledger: the divergence, the digests in the catalogue objects, verification against them, the report | The ledger flow | `TestRestoreRaisesDivergence`, the verifier's inputs checked |
| 17 | Restore into an empty cluster: the setup mode, the control files, the join in restore-member mode | Disaster recovery | T23 on three machines |
| 18 | The console | The Backup page | Component and end-to-end tests |
| 19 | The CLI, the guide chapter (backup and disaster recovery, the limits), the wiki | Documentation | The CLI tests, the document checks of `dev/documentation.md` |
| 20 | Packaging (the helper in the main package **and in both images**, with the PostgreSQL tools of 24a: `pg_basebackup`, `pg_combinebackup`, `pg_verifybackup`, `pg_waldump`), upgrade and mixed-version tests | Packages and images | The packaging tests, a clean Debian and RPM run, the image test |
| 21 | The write-load restore test and the fault matrix on both majors | The proof of the requirement of task 11 | The results kept in the review |
| 22 | The full run on both majors | | The gate of the project, once, at the end |
| 23 | The independent reviews (facts against the code, safety, operability) and their corrections | | The reviews' records |
| 24 | The measurements of section 27, the defaults and the figures of the guide | The calibrated estimate | The measurement report |

**Taking turns with other phases.** Phases 19, 20 and 21 ship with release 0.3.0, before this phase, so their contract revisions, migrations, exclusion triggers and internal API blocks are already in the tree when this phase starts; this phase takes the next free numbers at its merge. Phases 23 and 24 follow it in release 0.4.0 (phase 24 after this phase with both directions together; phase 17 last) and take turns with it at the same places. The shared places are: the **contract revision**, the **migration numbers** (the next free at the merge, from the allocation table; **this phase replaces no shared trigger function**: it adds its own function and trigger and its rows to the shared exclusion matrix), the **internal API block** (each phase adds its calls at the end of the table), the **lists of kinds**
in `internal/ops/ext_preload.go` (the backup kinds are added to the `ActiveFor` list and to `preloadHazardKinds`, one line each) and to `giveWayKinds` (the exhaustive test fails until they are in), `internal/instance/render.go` (this phase adds a typed field and one hba line; phase 20 changes the same file), `internal/instance/manager.go` (the `restoring` role state and a start check, with phase 20's and phase 19's checks), `internal/failover` and `internal/leader` (this phase only
reads the marker), `kingres/packaging` (this phase changes **no** line of the unit; it adds files), `web/src/router`, the navigation and the Servers page (a card component, one line each), `internal/cli` (a file of its own and one line in the registry), the work log and the wiki. Each side announces in the work log the revision and migration numbers it takes before it merges, and after a merge the other runs only the tests that the rebase touched.

## 29. Open points

### Decided by the owner (2026-11-30)

All seventeen questions B-a to B-q are decided; they are listed in the section "Owner decisions of 2026-11-30" at the top and in [ADR 0052](../adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md). The three questions of the review of 2026-11-30 and the two of the integration plan are answered and listed in the section "Owner decisions of 2026-11-30" (R-P22-1 to R-P22-3, R-INT-3, R-INT-2). **Nothing in this document waits for the owner.**
### Needs verification (each names the test that settles it; none is presented as fact above)

the tar stream upload, with the per-member digests compared with the manifest, and the fetch under random failures (T25, T26); whether the summarizer, once turned on at a new primary, covers part of the gap and what the promotion time is with and without it (T6, T22, section 27); the end-of-archive target at the last complete record (T27); whether two simultaneous callers of the restore barrier are serialised (`ha.c:876-898`, `TestTwoBarrierCallers`); the keeper of phase 24 refusing to resume across a restore epoch (relied on, phase 24); the cost of `always` on the standbys (T3: P11 is verified in this tree, a standby with `on` does not archive what it received, so T3 only sizes the cost); the 19 variant of the incremental backup tools (P13, step 1); that `pg_combinebackup` and the other binaries are in the staged tree (K27: read the tree); the restart of archiving and `config.restart` for exactly the pending instances (T22); NFS: user ids, soft mounts, version, mount propagation into the unit's namespace (T21); that every worker of `kingres_shard` and
`kingres_ledger` stays down in a paused hot standby and that nothing of the scratch connects to a live port (T19); the restore of a point taken in each phase of a bucket move with the slot gone, and sequences of distributed tables (T18); the promotion at a paused recovery and the timeline numbers against the archive's history (T8); columnar tables in an incremental chain (T17); the system identifier across `pg_upgrade` (T24); the reuse of the phase 14 export and import code for the scratch (S-R1); the setup's
join and certificate steps with an existing authority (T23); the ledger verifier's inputs for the digests in the catalogue objects (step 16); the **phase 20 WAL directory** as built (13.6); the file-system checks of 8.3 under the unit's sandbox (`/proc/self/mountinfo`, `statfs`).

### In the requirements, said plainly

- **Incremental restore** in the owner's sense (restoring only what changed) is not a thing PostgreSQL's physical restore does: a restore always rebuilds the **whole instance** from a chain (a full backup and its incrementals); what is incremental is the **backup**, and a delta restore (reusing files that are already right) is not offered by the native engine (3.2).
- **Per database and per table** means "through a scratch restore of an instance", at the price of restoring an instance for every such restore (and an instance of every group for a distributed table); the time is the instance's, not the table's, unless the optimisation of T16 turns out to work.
- **A cluster is restored to a restore point, never to a time of day**; a restore point costs a short barrier on distributed commits (K18).
- **One group cannot go back alone**; a group restored to the end of its WAL may break the atomicity of distributed transactions at the edge of the loss (14).
- **A backup is restored by the PostgreSQL major that made it** (24).
- **The ledger is rewound by a restore** and says so; the administrator acknowledges (16).
- **Another PostgreSQL as a target** is not a place to store a physical backup (8.4).
- **The credentials of the repository sit on every server in a sealed file whose key is on the same disk**; this protects a copy of the file and not a person who is the service user (8.5).

### Differences from the architecture section

The roadmap's task 3 says the archive is "managed by the feature itself" and keeps the four parameters refused: this design does that with a **typed block of the managed file**, and says that `archive_mode` needs **one restart offered and taken by an administrator** (the roadmap did not say). Task 4's "taken from a standby where there is one" is kept with the fallback of P5. Task 7's "into an empty cluster and in place" is split: in place is full, an empty cluster is the **same addresses** (B-g). Task 9's "never over the live object
unless the administrator asks for exactly that" is **narrower here**: the first version has no way to ask (R12). The roadmap's recommendation for B-a (pgBackRest if its trials pass) is **not followed**: the owner chose the native engine (B-a). Task 5's restore points "on a schedule" become restore points around every backup run, with a schedule that an administrator can add (B-f, B-q), and task 6's verification "on a schedule" becomes verification on request (B-i).

## 29a. The review of 2026-12-02: what changed and what stays open

An independent review of the code of this phase found four high and eleven medium findings. Nothing of the phase is released, so the format of an encrypted object (`KBE1`), migrations 0090 and 0091 and the contract 0.42.0 changed in place. The choices:

- **H1, the key of an object (17).** A shared-key object is no longer sealed with the repository key itself under a nonce of 4 random bytes and a counter (two objects with one prefix, a birthday at about 65 000 objects, would have met under one key and one nonce): the key of an object is HKDF-SHA256 of the repository key, a random salt of 16 bytes kept in the header (and so in what authenticates every chunk), and the repository and the path of the object. The format label stays `KBE1` because nothing was released.
- **H2, who may roll back (6.4, 13.2).** The row of the catalogue says `running` while the executor works as well as while the restore is paused, so a rollback, a resume and a takeover now read the state of the **task**: only a paused task is rolled back, resumed or taken over. The rollback ends the paused task first with a cancel that is conditional on the state "paused" (so nothing resumes it between the check and the rollback), then starts under the one subject `cluster/backup-restore`; a rollback that was cut short is asked for again on the task that it cancelled. `backup.restore.rollback` is in the exclusion matrix of 6.3 (it refuses the tasks that a cluster restore refuses, and is itself refused beside a running restore, an unfinished backup or server operation).
- **H3, the digest of a large object (8.6).** A store takes the metadata of an object when a multipart upload begins, when the digest is not known. After the upload completes the object is copied onto itself with the metadata replaced (`x-amz-copy-source`, `x-amz-metadata-directive: REPLACE`), which every store that speaks S3 does on its own side. A sidecar object was **not** chosen: it needs the listing, the deletion, the rename and the copy of the repository to know of a second kind of object, and a crash between the two writes leaves an object without a digest that cannot be told from a damaged one. The price: an object over 5 GiB (the most a store copies in one request) is refused by the upload; a file of PostgreSQL is at most 1 GiB and a WAL segment at most 1 GiB.
- **H4, new access keys (8.5).** The keys are tried first, through a store that is opened from the keys held in memory (the identity file and the key canary are written with them); only a success seals them and counts a generation. When a step after the seal fails, the keys that worked are put back under the generation that was counted.
- **M1, the hold on the restored instances (13.2).** The restored directory carries the access rules of its backup. A cluster restore asks the swap to put the hold rules on the restored instance at once (before it starts and is promoted); the hold is lifted only by the end of the restore (the step that lets the clients in), or by a rollback.
- **M2, M3, L9, the instance steps (14).** A rollback that is repeated on a data directory that is the old one releases the archive that the swap left held. A swap that stopped between its two renames is finished by a repeat, and the record that there was no old directory is written before the restored directory is moved in. The state file of a restore is written through a temporary file of its own with a sync, as the other state files are.
- **M4, the store of a directory.** A sidecar without an object is removed by a write that must not overwrite only when it is old (10 seconds); a young one is a writer that is publishing now, and that writer wins. After a lost race only the sidecar that is one's own link is removed.
- **M5, the counters of the helper.** The segments that an abandoned archive drops are written to a file that is only appended to (`backup/instances/<id>.dropped`), so the helper never reads, changes and writes the state file that the abandon writes.
- **M6, the sequences (13.5).** A sequence is raised in its own direction (down for a negative increment), inside its minimum and maximum (those of the restored database, which is the one that is set), and one with less room than the margin is set to its limit and named in the detail of the step, never refused after the point of no return; a value that a sequence cannot take is skipped. The sequences of the maintenance database `postgres` are read and raised too (only `kingres_system` is internal).
- **M7, a repository that is encrypted to a public key (17).** No server holds the private key and this release has no way to give it to a task. The expiry of backups, their verification and the planning of a restore (and so every restore) are refused at once with 409 `credentials_missing`, before anything changes; the answer of the creation and the repository say so in their warnings, and so does the console. **Follow-up:** a way to deliver the private key to one operation (a typed key that is held in memory for the length of a task, or a key held by the administrator's client).
- **M8, who may restore a table or a database (15.1).** A restore gives back old data, so a person who is not `kingres_admin` may restore a table only when the role holds the SELECT privilege on the live table (a table that is gone, or one the role cannot see, is for the administrator), and a database only when the role owns the live database (directly or through a role it is a member of; the right to connect is proved by the session). Otherwise the task fails with the code `forbidden` before the backup is read.
- **M9, the rollback of a cluster (13.2).** Before the first directory is moved every group is asked at its host whether its restored instance was promoted (the step `promoted-check`, which changes nothing); one promoted group anywhere stops the rollback. The promotion mark is written to every server before a group is promoted, and a server that does not take it stops the promotion.
- **M10, the backup of a time or of the end of the archive (13.1).** A restore to a time or to the end of the archive ends on the newest timeline of the archive, so the backup it starts from must be on the path to that timeline (the history file proves it), as for a restore point; a newer backup of an abandoned branch is not used.
- **M11, the key of a server (8.5).** The key is written to a file of its own, synced and linked into place, an empty key file (a creation that was cut) is no key, and the directory is synced.
- **L1, L3.** The directories of the record of a backup are cleaned with the rules of a tar member before they are made; a fetch of the archive reads no more than the plain size that it recorded (1 GiB when none was).
- **L4, L5, L7 (fixed).** The bytes of a WAL file that a push sends are hashed on the way, and an object whose digest is not the one that was taken first is deleted and the push fails (the files are immutable, so this is defence in depth). An S3 write that must not overwrite sends `If-None-Match: *`, so the store itself refuses it (412) when another pusher won between the check and the write; a store that ignores the header keeps the check in front of the write, which is all it had. A repository whose creation fails before the commit no longer leaves its sealed key file behind (the file is removed unless the row was committed); there is no test that injects a failure between the seal and the commit.
- **L2, L6, L10 (kept, said here).** (L2) A directory repository resolves its root and not the directories inside it: a symbolic link that is placed in the repository is followed. The repository is trusted (its identity file and the rule that it is not on the data disk), and a repository where an attacker may create links is not safe for anything else either; the follow-up is `openat`-style opening with no following below the root. (L6) The private key that a restore of a public-key repository gives the restore command through the environment reaches every process that the restored instance starts (the postmaster and its children keep the environment); the key is a read key of the repository and not of the data, and the administrator who restores holds it anyway. Follow-up: scrub it from the environment of the server process before it starts, with the way of M7. (L10) A sealed object cannot tell that it was replaced by an older version of the same path (every chunk is bound to the path, the repository and the header, not to a version); this is by design, and what a replacement of that kind needs (write access to the repository) also lets the writer delete the object.
- **L8.** `expireBackups` needs `kingres_admin` (contract, handler, kingres-cli, console, guide): it deletes backups and WAL for good.

**The second review (of the fixes above)** found more, fixed in the same way:

- **N1, the sequences that were unused at the point.** Every sequence is read, used or not; one that handed out nothing is marked `NeverCalled` and has the value before its first. A sequence that was unused at the restore point and used since is raised over what it handed out (an identity column's sequence too); one that nobody used is left alone.
- **N2, a promotion mark that was not taken.** When a server does not take the mark, nothing is promoted, and the mark is taken off the local journal again (and mirrored again), so that the journal never says promoted for a promotion that was not made, which would refuse the rollback for good.
- **N5 (M8), row-level security.** A person who is not `kingres_admin` may not restore a table that has row-level security enabled or forced (`forbidden`): the rows that the policies show the role now are not the rows of the backup. The rule is that the **live** table of the same name decides access to the **old** data (its SELECT privilege, its row security); a table that was dropped or renamed is for the administrator.
- **M7 (residue).** An incremental backup run reads the manifest of the backup before it, so it is refused as the other reading operations are; the schedules skip an expiry or an incremental run of such a repository with a recorded reason (`schedule.Skip`) instead of failing at every time.
- **N3.** An object that is known to be over 5 GiB is refused before anything is read or sent (`PutOptions.Size`). **On a bucket with versioning the copy onto itself that records the digest creates a second version of every object that went by parts**; a lifecycle rule that expires old versions keeps the cost down, and the first version (without the digest) is never read by the product.
- **N4.** The fingerprint and the holders of new keys are written in one transaction after the sealed file was read back, so that keys that are put back are the keys that the catalogue shows.

**Open after the review.** The low findings L2, L6 and L10 are kept as said above (follow-ups for L2 and L6). The key delivery of M7 is the one known limit that an administrator meets. The cluster tests that these changes owe are listed in the worklog.

## Note of 2026-12-05: the shared credential store of 0.4.0 changes this design

The credential store of release 0.4.0 is designed in [credential-store-040.md](credential-store-040.md) and decided in [ADR 0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md) (accepted 2026-12-05). Phase 22 must change as follows when it is built: (1) **phase 22 deletes its own `internal/backup/credstore`**; its tests become tests of the kinds `backup.s3` and `backup.repokey` on the shared store; (2) **the fingerprint column and `cred_generation` go away** (the record holds the generation and the token only; no value derived from a secret is kept in the system database); (3) **the private key of the restore moves from the environment to a file** (design section 11.2). The wire type `CredentialsWire` and the task `backup.repository.credentials` keep their shape and call the store. The key of an encrypted repository has the one-time recovery sheet and no export (Q3 A). Where this note and the text above differ, the note stands.

## Note of 2026-12-08: phase 22 is on the shared credential store (branch 040-fu)

The note of 2026-12-05 is carried out. `internal/backup/credstore` is gone; `internal/backup/repocreds` is how the feature uses [ADR 0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md). A repository has two secrets, named by random ids that its catalogue row holds (`s3_secret_id`, `key_secret_id`): `backup.s3` (access key id, secret access key, session token; bound to the endpoint, region, bucket, addressing style and the digest of the CA bundle) and `backup.repokey` (the shared key or the public key; bound to the repository, a key id and the mode). Departures from the note, with the reason: (1) the catalogue keeps `cred_generation` as the number of key changes that the repository shows (the store's own generation is internal and a list of repositories would otherwise need a store read for each); `cred_salt` and `cred_fingerprint` are gone and the response member `credentials.fingerprint` is removed from the contract (the test of the response schemas refuses fingerprint-like members in the key answers); (2) the keys of an object store are kept only for an `https` endpoint, because the binding of `backup.s3` is https only (a decision of the store); a repository on a plain loopback endpoint can be made and used without keys, and `setBackupRepositoryCredentials` answers 422 for it; (3) the write calls run on the manager leader (they already forward there) and are stage, check against the real bucket (the identity file and the key canary are written with the new keys) and activate (`credsvc.Service.Rotate`); the creation of an encrypted repository stages and activates its key after the row is committed, and removes the row when that fails (the key was in memory only); (4) the task `backup.repository.credentials` stays for the contract but no longer carries or sends anything: it asks the store which servers hold the active generation and records the answer; a server that joins is brought level by the store's reconcile, and the internal calls `backup/credentials/put` and `backup/credentials/generation` are removed; (5) the helper (its own process) opens the store below the data directory with the key file that the state file names (`secretsKeyFile`, a path) and the binding of the repository; (6) the private key of a public-key restore is read from a file (`--private-key-file`, or the path in `KINGRES_BACKUP_PRIVATE_KEY_FILE`; mode 0600), no longer from the environment.

## Note of 2026-12-08: the restore and the two runs of the upgrade, and the state mixed (audit of the integration branch)

One rule, written before the code, for how the restore of phase 22 and the upgrade of phase 19 (package run `cluster.upgrade`, image run `cluster.upgrade.image`) meet. Exclusion rows live in the system database (migrations 0052 and 0054) and in the memory store (`internal/task/memstore.go`, `memstore_backup.go`); the preflight of the upgrade (`upgradesvc.upgradeRefusedKinds`) and the fence of the restore (`restorestate.serverChanging`) read the same sets.

1. **KX014 (an upgrade never starts beside a restore).** A task of kind `cluster.upgrade` or `cluster.upgrade.image` is refused while a `backup.restore.cluster`, `backup.restore.instance` or `backup.restore.rollback` is pending, running or paused. The two kinds join the other server-changing kinds of KX014 (the fence of the restore already lists both). The preflight of the upgrade refuses for the same reason (every `backup.restore.*` task that is unfinished, the restores of a table or of a database included, because a restore of those loads rows through the cluster the upgrade is about to restart).
2. **KX015 (a restore of a cluster is the exit of a failed upgrade, and only of the package run).** A cluster, instance, rollback or cleanup restore is not refused by an unfinished `cluster.upgrade` (the state `mixed` and a stopped or paused run: the documented exit, 24). It **is** refused by an unfinished `cluster.upgrade.image`: the exit of a run in a container would be a restore of the cluster in a container, which is "not available in a container" (24a: the entry point stops the instances when the control plane exits and the pod addresses change), and that refusal is not built, so the refusal by the exclusion is the guard until it is. The memory store always had this set; the database now has the same (M3 of the audit: the one set is `backupRestores` against `backupRefusers` without `cluster.upgrade`).
3. **KX010 (the state mixed).** The new kinds that are not on the allow-list of phase 19 are refused while the state is `mixed`: `database.clone`, `database.reopen`, every `database.snapshot.*` and `table.snapshot.*`, `backup.restore.table`, `backup.restore.database`, `backup.verify` and `backup.enable`. `backup.run` and `backup.restorepoint` are already refused by the state (KX013), the cluster, instance, rollback and cleanup restores are the exit (item 2), and `backup.disable`, `backup.expire` and the repository and archive tasks of this phase change no data of the cluster, so they stay allowed.
4. The reading of the upgrade by the plan of a cluster restore (`ReadUpgrade`) reads the newest task of either kind.
