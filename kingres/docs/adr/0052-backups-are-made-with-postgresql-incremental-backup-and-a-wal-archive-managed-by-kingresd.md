<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0052: Backups are made with PostgreSQL's incremental backup and a WAL archive managed by kingresd

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 22: backup and restore", decisions B-a to B-q; decided by the project owner on 2026-11-30

## Context

KingresDB makes no backups today. Phase 22 adds them: full and incremental backups of every shard group, a WAL archive for recovery to a point,
coordinated restore points for the whole cluster, verification by test restores, and restore of a cluster, of one instance, of a database and of a
table, all from the console and `kingres-cli`. The design ([design/backup-restore-phase22.md](../design/backup-restore-phase22.md)) left seventeen
questions to the owner. This record keeps the ones that shape the architecture and that a later change must not undo by accident.

The engine was the largest of them. Either pgBackRest, a mature tool, would be packaged with KingresDB and driven by `kingresd`, or PostgreSQL's own
incremental backup (`summarize_wal`, `pg_basebackup --incremental`, `pg_combinebackup`, which both majors ship from the same source tree as the server)
would be used with a storage layer written by the project. The design had recommended pgBackRest if trials passed. The owner chose the second way.

## Decision

**The engine (B-a).** Backups are made with PostgreSQL's own incremental backup. The project writes the layer around it: the helper `kingres-backup`
(the `archive_command`, and the `restore_command` that a restore gives as a start option), the repository format and its atomic publication, an S3
client built on the existing request signature (`internal/anchor/sigv4`), retention that understands chains of a full backup and its incrementals, and
verification. pgBackRest is not used and not packaged. The engine sits behind one Go interface with one implementation and a fake for the tests.

**The repositories (B-c, B-d).** Two kinds in the first version: an S3-compatible store and a directory (NFS and an attached disk are directories
mounted below `/var/lib/kingres`; the unit is not widened, ADR 0051). Azure, Google Cloud and SFTP come later. There is no repository kept inside a
PostgreSQL database: a copy on another PostgreSQL is the live transfer of phase 24, which is not a backup of an earlier moment.

**Archiving on every instance (B-l, B-h, B-m).** The archive is configured by a typed block of the managed file, after the override file, so that
the four refused parameters stay refused on the Configuration page. Every instance of a group runs with `archive_mode = always` and uploads the WAL
it has; the helper accepts the same content under a known name and refuses different content, so double uploads are harmless and a failover cannot
leave a hole in the archive. There is no `on` mode and no setting for it. `archive_mode` needs a restart: switching backup on stages the change and
offers the restart of every instance, taken only by an administrator; there is no option that prepares new clusters in advance, so that off means
nothing. `archive_timeout` is 300 seconds while backup is on.

**The exits of the archive (B-k).** WAL is never discarded unarchived without a record. The exit that works without the control plane is a local
abandon command on the server (typed confirmation) that marks the chain broken. An optional automatic abandon at a disk level the administrator sets
exists, is off by default, and is enabled only with a typed acknowledgement that a chain break will happen by itself.

**Encryption (B-e, B-o).** Objects of an encrypted repository are sealed with AES-256-GCM bound to the repository, the path and the backup label.
Two custodies are offered: the cluster holds the key, with a recovery sheet printed once and checked by an operation that compares the sheet with the
repository (the default); or the administrator holds the key, with objects sealed to a public key so that no server can read them. A key manager (KMS
or Vault) is not in the first version. An unencrypted repository is allowed behind a plain warning in the console and the audit log; the default in
the creation dialog is encrypted.

**Restore points (B-f, B-q).** The cluster takes a coordinated restore point immediately before and after every backup run, and before an extension
update. It has no schedule of its own by default; an administrator can add, change and remove one in the console after the feature is switched on.

**Verification (B-i).** A test restore runs only on request; the product never starts one. Consequently every backup is shown as unverified until
someone has run a test restore, and the alert about a missing verified backup is not raised by default: its threshold setting defaults to off and an
administrator who verifies on a rhythm of their own can set it.

**Restore (B-g, B-j, B-n, B-p).** A lost cluster is restored onto the same server addresses only. A ledger table can be restored by itself and is
labelled "not a ledger". A cluster restore always keeps the old data directories side by side until an administrator removes them; there is no
replace mode. Every restore ends by submitting a full backup of every group, so that a new history has a base at once.

**The release (B-b and the release plan).** Cluster, instance, database and table restore ship together, in one release. Phase 22 ships after
release 0.3.0, as the first item of the next release (0.4.0 unless the owner names another number).

## Consequences

- **The project carries the storage layer.** The helper, the repository format, the S3 client, retention and verification are new code that must be
  proven by the project's own tests before the first backup is trusted: restore tests of every kind on both majors, a restore under a write load, and
  faults at every step. There is no third-party tool with years of use under the backups.
- **No backup is shown as verified unless someone has run a test restore.** The console shows "unverified" and the last verified backup (or none) as
  plain information; the guide says how to ask for a verification. The finishing of a major upgrade requires a complete backup of the new major, not a
  verified one.
- **Both majors from one source, no third-party component** in the packages. The incremental backup finds the changed blocks from the server's WAL
  summaries, but needs `summarize_wal` and its summaries (kept 14 days by default); an incremental that cannot be made falls back to a full one by a
  setting.
- **A restore needs disk.** `pg_combinebackup` reads directories, so a restore downloads the chain and needs room for it and for the output, and a
  cluster restore needs room for the old copy beside the restored one. The plan computes both and refuses a server without room. There is no delta
  restore and no selective restore of databases.
- **A cluster has only the consistent targets that backups give**: two restore points around each run, plus any schedule an administrator adds. A time
  of day is never a target for a cluster.
- **Every standby uploads its group's WAL too**: twice the upload and the requests for a group with one standby, three times with two.
- **Backup needs one planned restart of every instance** (a primary restarting is downtime for its group), taken by an administrator.
- **A site with no storage** has only a directory or an S3 store to choose; another PostgreSQL is a live copy, not a repository.
- **Restore onto other addresses** is a documented manual procedure until a later release.
- **Needs verification** (trials named in the design): the S3 client against real stores (T4), block-level incrementals and restore of a chain on both
  majors (T6, T8), the replication connection of the service role (T14), NFS behaviour under the unit (T21), the restart of archiving (T22), the tar
  stream upload and a store that drops connections (T25, T26).

## Alternatives considered

- **pgBackRest packaged and driven by kingresd** (the design's recommendation if trials passed). Mature storage, retention and checking, a restore that
  resolves a chain itself, a delta restore and repositories beyond S3 and a directory. Not chosen: it is a third-party build per PostgreSQL major with
  its own cadence, PostgreSQL 19 of this fork may not be known to it, its encryption is a symmetric pass on every server so an administrator-held key
  is impossible, and its incremental is file level by default. Its trials left the build order.
- **Decide after trials.** Run trials first and let them choose. Not chosen: the owner decided the engine.
- **Also the cloud stores of pgBackRest** (Azure, Google Cloud, SFTP). Needs the other engine; a later addition.
- **A repository inside a PostgreSQL database** (large objects). Slow for large backups, loads and bloats the target, and the backup of that database
  becomes a new problem. Not chosen (B-d).
- **A key held only by the cluster, or only by the administrator.** Each alone is simpler; both are offered (B-e).
- **Restore points every 6 hours or every hour by default.** Not chosen (B-f): they cost a short pause of distributed commits that the owner does not
  want without being asked; a schedule can be added in the console.
- **Verification weekly or after every full backup.** Not chosen (B-i): no cost unless asked.
- **`archive_mode = on` on the standbys with a hole check after every failover.** Cheaper, but a failover during an archive outage costs a broken chain
  and a full backup. Not chosen (B-l).
- **An option that prepares new clusters for archiving**, to avoid a later restart. Not chosen (B-h): it would run a helper at every segment while
  backup is off.
- **A replace mode that deletes the old data first**, and **restore onto new addresses**, and **a manual-only exit from a full disk**. Not chosen or
  not in the first version (B-n, B-g, B-k).

Note of 2026-11-30 (ADR 0058): the release is now fixed: phase 22 is the first item of release 0.4.0, which carries phases 22, 23, 24 and 17 in this order ([ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). The words "the next release (0.4.0 unless the owner names another number)" above are replaced by that; no decision of this record changes.

Note of 2026-11-30 (review of the design): no decision of this record changes. Consequences that the review made explicit: (1) the WAL summarizer is on only in the primary of each group, because a promotion waits for the summarizer of the promoted instance; the price is a full backup after a failover or switchover and incrementals taken from the primary only; (2) with the restore points of B-f and B-q the recovery point of a **cluster** is the age of the newest restore point, up to a backup interval, and the five minutes of B-m (`archive_timeout` 300 seconds) bound only the loss of one group restored alone to the end of its WAL; the object count of B-m is one compressed 16 MiB object per period from every instance with WAL activity; (3) a restore ends with a full backup and its history file is archived before the restore finishes; (4) a cluster restore increments a restore epoch that the live transfer of phase 24 must refuse to resume across; (5) an instance restore fences only its own group. The questions that these consequences raise for the owner are R-P22-1 to R-P22-3.

Note of 2026-11-30 (second round of owner decisions): no decision of this record changes; five are added. The recovery point of a cluster is chosen by the administrator at switch-on, with the cluster recovery point and the pauses a day shown and no pre-filled default (R-P22-1); if the setup cannot be given an existing certificate authority the first release ships a guided manual procedure for the identity step of a restore into an empty cluster (R-P22-2); switching backup on requires an exit level or a typed acknowledgement on a server whose WAL is on the shared WAL device (R-P22-3); the commit barrier is capped in total per minute, adjustable, by a gate that this phase builds (R-INT-3); release 0.3.0 ships the console upgrade of phase 19 with a backup confirmed by the administrator, and from this release the managed backup is the recovery from a failed upgrade (R-INT-2).
