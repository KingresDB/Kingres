<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Mirrors of other databases (phase 25, change data capture)

A **mirror** keeps tables of another database (a source) as read-only tables of a database of this cluster, and can end in a **cutover** that turns the mirror into an ordinary, writable copy. The design is `docs/design/cdc-phase25.md`; this page says what is built in the tree today and what is not.

**State of the build.** Built: the settings (`cdc` block of the cluster settings, off by default), the sources with their secret in the credential store (kind `cdc-source`), the records of mirrors and their tables, the REST operations (tag `Cdc`, 33 operations), `kingres-cli cdc`, the console (Mirrors), the write guard (roles, function, triggers, privileges), the audit of the guard with its repair, the alerts and metrics of the keeper, the refusal of other operations while a mirror is active, and (released in 0.5.0) the runner (package `kingres-cdc`, image `-cdc`), the drivers for the source kinds (see [change-data-capture.md](change-data-capture.md)), the snapshot, the stream and the cutover steps. On a server without the runner, every operation that needs it (preflight, start, stop, re-snapshot, cutover, finish) answers 503 `runner_unavailable` and changes nothing.

## The write guard

A mirrored table can be changed only by the applier role of its mirror. The guard is the owner role with no privileges, a trigger on every distributed and local table that refuses every other writer, and privileges that give the applier role `INSERT`, `UPDATE`, `DELETE` and `TRUNCATE`. A change of the guard (a missing trigger, a role that gained a write privilege, a changed function) is found by the keeper, which raises `mirrorGuardBroken`, writes the event `cdc.guardBroken` and starts the task `cdc.guard.repair` once for each set of findings. The statements the guard needs on a server are made on a server that was added before the rebalance moves a bucket to it.

### A reference table is protected by its privileges only

A table can be a mirror target as a **reference table** (decision P25-16), but **no trigger can be made on a reference table**, so nothing but its privileges keeps other roles from writing to it. Do not grant write privileges on a mirrored reference table to any role and do not make a role a member of `pg_write_all_data`: a superuser, a role granted `ALL` and a member of `pg_write_all_data` are not stopped there (trial X12). The keeper raises the alert `cdcReferenceWritable` (warning) when a role other than the applier can write to the table or a member of `pg_write_all_data` exists, and the console shows this note wherever a reference table of a mirror is listed.

## When the source truncates a table

`onTruncate` is `block` (the default) or `apply`, for the whole mirror and, per table, `inherit`, `block` or `apply`. It can be changed in both directions while the mirror runs (`kingres-cli cdc mirror settings set`, or the management panel of the console); each change is audited with the old and the new value and who made it. `block` stops the table and pauses the mirror until you decide (apply it, copy the table again, or stop mirroring it); a source that reloads tables routinely should use `apply`.

## Operations refused while a mirror is active

A mirror in an active state (every state but draft, preflight, ready, stopped, finished and failed) refuses, with 409 `mirror_active`, the drop, update, clone, snapshots and reopen of its database, the restore of its database or tables, a table operation on a mirrored table, and a restore of a whole cluster or instance. The exclusion rule of the system database lets a restore through when the task input says `endMirrors: true`, but no restore request of the contract (0.56.0) has that member, so in 0.5.0 such a restore is always refused while a mirror is active: stop the mirrors first (`kingres-cli cdc mirror stop-all`) and the restore then runs. This is what the design says (docs/design/cdc-phase25.md, section on phase 22: the field is asked of phase 22 and was not built). A mirror in `cutover` or `finishing` also refuses the moves of buckets and schemas that touch its tables. A failover is never refused or held up by a mirror. The rows are a trigger of the system database (migration 0061) and are tested against the Go rules for every state and operation.

## Changing a mirror that is not running (console)

The page of a mirror has "Edit settings" (`updateCdcMirror`, `kingres_admin`) while the mirror is `draft`, `ready` or `paused`; in any other state the button is disabled with the reason, as the server answers 409 `mirror_active`. It changes how names are cased on the target (`nameCase`), what a blocked table does (`onBlockedTable`) and how the first copy is made (`snapshotMode`). The tables and the options of the connector are changed with `kingres-cli cdc mirror update` or the REST operation (`options` replaces the whole object).

## A changed driver and a restore of the target (console)

The page of a mirror of a source that is not PostgreSQL has a panel "Driver and restore". It lists the digests of the driver of the source's kind that the servers report (`listCdcServers`), and says so when they differ (install the same driver everywhere first). A mirror records the digest of the driver it was started with; a start or a resume while a server holds another one is refused (409 `driver_changed`) until an administrator acknowledges that digest, and while the servers cannot be asked, or none reports a driver of the kind, it is refused with 503 (try again). A mirror started before 0.5.2 has no record: its first start or resume records the driver of that moment, so check the file before you resume it. The runner itself compares its jars with the manifest of the driver script (`driver_digest_mismatch`), not with the digest of the mirror. "Acknowledge this driver" records the acknowledgement of a digest (`confirmCdcDriver`, `kingres_admin`, audited) after a confirmation. "Go on from the restored position" (`resumeCdcMirrorAfterRestore`) is offered only to a mirror that is `broken` with `restore_epoch_changed` or `progress_behind_record`: the task checks that the source still has the restored position and leaves the mirror paused for you to resume. A PostgreSQL mirror does not have the panel: after a restore it copies the tables again. The CLI has the same as `cdc driver confirm` and `cdc mirror resume-after-restore`.

## Commands

`kingres-cli cdc` has `source`, `mirror`, `table`, `events`, `servers`, `driver confirm`, `settings`, `cutover` and `finish` groups; see `kingres-cli cdc --help`. The confirmations are typed texts: "stop the mirror", "copy the tables again", "repair the guard", "release the tables", "the writers of the source are stopped" and "finish the mirror: this cannot be undone". A source's password is read from a file, never from an argument.
