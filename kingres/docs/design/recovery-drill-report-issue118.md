<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Recovery drill reports: service recovery, restored redundancy and data verification, apart (issue 118)

Status: accepted for 0.6.0 (owner decision of 2026-12-22: issues 115, 117 and 118 are in 0.6.0). Decision record:
[ADR 0089](../adr/0089-a-recovery-drill-report-keeps-service-recovery-restored-redundancy-and-data-verification-apart.md).
Builds on the failover reports of [ha-phase5-part2.md](ha-phase5-part2.md) and the backup and restore of
[backup-restore-phase22.md](backup-restore-phase22.md).

## The question

After a primary is lost, three different things become true at three different times: the service works again (a client
can read, then write), the cluster is fully protected again (the requested number of synchronous standbys streams), and the
data is known to be right (nothing acknowledged was lost). An operator who measures a recovery objective needs each time.
Today they are spread over the failover task and its report, the replication state, the alerts and the backup verification
records, and nothing records when redundancy came back. The issue (a drill on three containers, a primary of a non-map group
stopped; a promotion seen 42.8 s after the stop, the task finished at 87.9 s, a transfer confirmed at 96.0 s) asks for one
exportable report that keeps them apart, marks what only a client can know as an external observation, leaves missing
evidence unknown, makes the duration of degraded redundancy a number per group (JSON and metrics), reports a restore drill
by the recovery point asked for, the last transaction confirmed in the restored copy, the verification result and the
application checks (a verified backup alone leaves the restore drill untested), gives a small example with a synthetic
operation log, and stays read-only except for explicit operator actions.

## Facts checked (code)

| # | Statement | Source |
|---|---|---|
| F1 | A failover run is a row of `kingres_cp.failover_run` (trigger `manual` or `automatic`, `started_at`, `finished_at`, `outcome`, `options`), one `failover_group` row per group (`promoted_at`, `started_at`, `finished_at`, old and new server, state) and `failover_event` rows with a time, the group, the step and a kind (`checked`, `frozen`, `promoted`, `writesResumed`, `done`, ...). The report id is the task id | migration 0011, `failover/steps.go` |
| F2 | The automatic failover decides from the silence of a server (`AutoServer.Silence`, at least the configured timeout) and starts the run; the time the silence began is **not** recorded anywhere | `failover/auto.go` |
| F3 | The leader's standby check (`standby.Leader.round`, every 10 s by default) polls each group's primary: `Streaming` lists the standbys that stream, `Without` says the group runs without its synchronous standby. It raises the alert `groupUnderReplicated` when fewer standbys stream than the replica count for three checks. **Nothing records when the shortage began or ended** except the alert (an alert has a raise and a clear time, but only after three checks and without the count) | `standby/leader.go` `round`, `underReplicated`, `recordReplicationState` |
| F4 | A restore is a row of `kingres_cp.backup_restore` (kind, `target` with `type` restorePoint, time or latest, state, `result` with `restoredAt`, `restorePoint`, `backup`), a verification a row of `kingres_cp.backup_verification` (backup id, mode, state, result, times). The backup guide already says that milestone (b) "a verified backup exists" is not milestone (c) "a restore was tried" | migration 0053, `operator-guide.md` |
| F5 | Nothing of KingresDB can see a client: the first successful client read, the first committed client write, the last transaction a client had confirmed and the checks of an application are known only to whoever ran them | by construction |

## Decisions

1. **Redundancy episodes are recorded.** The leader's standby check keeps, per shard group, an *episode*: it opens when the
   number of streaming standbys is below the requested replica count (the cluster setting `replica.default`, the same number and the same
   rule as the alert `groupUnderReplicated`: a ring too small to hold that many standbys is short for ever, in both places) and closes when it
   is back at it. An episode has its group, `started_at`, `ended_at` (null while
   open), the requested count, the lowest count seen and the last count. It opens at the first check that sees the shortage
   (not after three), so its resolution is the check interval (10 s by default), which every report states (`resolutionSeconds`).
   A check that cannot reach the group's primary changes nothing: the episode stays as it was and the report says the
   observation is old when it is. Migration 0065, table `kingres_cp.redundancy_episode`.
2. **Detection is recorded for an automatic failover.** The run's `options` get `detectedAt` (the start of the silence the
   automatic decision used) and `silenceSeconds`. A manual failover has no detection time: it is `unknown` in the report.
3. **External observations are recorded by an operator, append only.** `POST /recovery/observations` (`kingres_ops`) adds one
   observation to a failover report or a restore: `kind` (`clientRead`, `clientWrite`, `dataCheck`, `applicationCheck`,
   `lastConfirmedTransaction`), `observedAt` (not in the future by more than five minutes), `result` (`pass`, `fail`, or none for
   `lastConfirmedTransaction`), an optional group, a name and up to 500 characters of text (never a secret). The source is always
   `external`; the recorder's role is stored. It changes no state of the cluster, cannot be edited or deleted, is audited, and a
   subject takes at most 200. Migration 0066, table `kingres_cp.recovery_observation`.
4. **The failover recovery report** is `GET /failover/reports/{reportId}/recovery`: per group one timeline with `detected`,
   `decided` (the task started), `promoted`, `writesResumed`, `taskFinished`, `firstClientRead`, `firstClientWrite` and
   `redundancyRestored`. Each milestone has its time (null = unknown), its source (`recorded`, `derived`, `external`) and, where
   there is one, a link (task id, alert id, episode id). Durations are measured from one stated reference (`detected`, else
   `decided`), never mixed. Redundancy has its own block: requested, lowest and last count, degraded since, restored at, seconds
   degraded (still counting while open), the open alert and the outstanding action in words. A group with no episode **and** no
   evidence says `redundancyRestored` is unknown, not instant.
5. **The restore drill report** is `GET /backup/restores/{restoreId}/drill` and the list `GET /backup/restore-drills`: the
   requested recovery point (the target of the restore), the restored point the restore reports, the backup it used and its
   verification state, the last confirmed transaction and the application checks that were recorded (external), and one status:
   `untested` (no restore of this kind finished, only a verification), `inProgress`, `passed` (the restore completed, and every
   recorded check passed, and at least one `lastConfirmedTransaction` or check was recorded), `completedUnchecked` (the restore
   completed but nothing external was recorded: the data are **not** verified) or `failed`. A verified backup alone is `untested`.
6. **Metrics:** `kingres_group_redundancy_degraded_seconds{group}` (0 when whole), `kingres_group_redundancy_episodes_total{group}`
   and `kingres_group_redundancy_last_episode_seconds{group}` on `/metrics`, read from the system database at the scrape.
   `GET /replication/redundancy-episodes` lists the episodes (JSON for alerting and for the report of a period).
7. **Read-only.** The reports change nothing. A drill that changes state (a failover, a restore) is started by the operator with
   the existing operations and their confirmations; recording an observation is the one write and only adds a note.
8. **What is not claimed.** The report never states an outage duration or a recovery point objective: the first failed client
   request and the loss of an acknowledged operation are not seen by the product, only by a continuous client. The example
   below shows how a client measures them and records them as observations.
9. **CLI, console and docs.** `kingres-cli failover recovery REPORT-ID`, `recovery observe ...`, `backup restore-drill [ID]`,
   `replication redundancy`; the failover report page of the console shows the recovery timeline and the restore page the drill
   card; the guide chapter "Recovery drills" with the example (a synthetic operation log kept by a small client in an isolated
   environment: every operation is numbered and written to a log table with its outcome `acked`, `failed` or `unknown`; after the
   recovery the log is reconciled with the database: acknowledged operations that are missing are a data loss, rows that are not
   in the log are duplicates or unknown outcomes).

## Interface

```
RecoveryReport    reportId, trigger, outcome, startedAt, finishedAt, resolutionSeconds, groups[]
  group           shardGroupId, fromServerId, toServerId, reference {kind, at}, milestones[] {kind, at, source, detail, link},
                  durations {toPromoted, toWritesResumed, toTaskFinished, toFirstClientRead, toFirstClientWrite, toRedundancyRestored} (seconds or null),
                  redundancy {requested, lowestStreaming, lastStreaming, degradedSince, restoredAt, degradedSeconds, episodeId, open, alert, outstandingAction},
                  observations[] (the external ones of this group)
RestoreDrill      restoreId, kind, state, status, requestedRecoveryPoint, restoredTo, backup {id, verification}, lastConfirmedTransaction,
                  checks[] {name, result, observedAt, observer}, unknown[] (what is missing)
```

## Tests

Pure builders (a timeline from rows: automatic and manual failover, a group without evidence, a still open episode, observations
before and after, the reference choice); the episode rule (open, lowest count, close, an unreachable primary changes nothing, a
requested count that changes); the drill status table (verification only is `untested`); the store against PostgreSQL
(episodes and observations round trip, limits); HTTP (roles, 404, 422, audit); CLI; console; and on a cluster test the episode
that opens when a standby is stopped and closes when it streams again.

## What an independent reviewer should check

That no timestamp is invented (every null stays null), that durations always use one reference, that the status table cannot
read a verification as a tested restore, the cap and validation of observations (no secret, size, time), that the episode
recorder cannot open two episodes for one group, and the wording of what is not claimed.

## Revision 2: rules added after the independent review (2026-12-22)

These rules replace the looser wording above where they differ.

1. **Subject ids are canonical.** `subjectId` is the plain decimal number (`5`, never `05` or `+5`): a different spelling is 422, and the table
   refuses it too. The count against the cap of 200 and the insert are made under one lock of the subject, so two requests cannot both take the last
   place.
2. **A read or write needs a result and a group.** A `clientRead` or `clientWrite` without `result` is 422 (a read that was only tried is not a
   success); only `result: pass` is ever a milestone. On a failover report it also names its group (an observation never counts for groups it did not
   name; `dataCheck`, `applicationCheck` and `lastConfirmedTransaction` may name none).
3. **Window rule.** An observation counts only inside the window of its subject. A client read or write before the failover started is refused
   (422) when it is recorded, and any that lies before the reference is shown with `outsideWindow` and never becomes a milestone or a duration. A data
   or application check needs a completed restore and a time at or after the restore finished (422 otherwise; the finish time is the first one, the
   cleanup step no longer moves it); a check read as before the end is `outsideWindow` and never counts. A last confirmed transaction is by nature
   before the loss and has no window.
4. **`passed` needs a passed data or application check.** After the window rule: `passed` = the restore completed, at least one data or application
   check passed, and no check's latest result is a failure (of several results of the same check, kind and name, the latest counts, so a typing mistake
   is corrected by recording the check again). A last confirmed transaction alone is `completedUnchecked`. The unknown list says so.
5. **Episodes end honestly.** An open episode ends (reason `notRequested`) when the replica count is 0 or the ring has one server, and (reason
   `groupGone`) when its group leaves the topology. An episode that ended for either reason is never attributed to a failover, and the gauge of a group
   with no open episode is 0; an open episode whose last sighting is older than two minutes has no gauge sample (not a frozen number). An end seen after
   a gap longer than three checks (a leader change) is marked `endUncertain`, and the report says `restoredAtIsUpperBound`.
6. **Which episode belongs to a failover.** The episode that contains the start of the run (the shortage goes on; `preExisting` is true when it began
   before the start), else the first one that began after the start and no later than five minutes after the group finished.
7. **Detection time** is taken where the silence is measured (the evaluation of the automatic failover) and carried to the start of the task; the wait
   for a rebalance to stop and the back-off of a failed start do not move it.
8. **Metrics** are written by the manager leader only. **Append only** also holds against TRUNCATE.
9. **Not done, and why.** (a) No cache or rate limit for `getConfigReadiness` (issue 117, review L6): it is a read of the leader that a read-only user
   can repeat; the same is true of every report of the leader, and the polling CLI waits two seconds between reads. (b) The free text of `name` and
   `detail` is not screened for secrets (L9): nothing can tell a secret from text; the CLI help and the guide say never to write one, the console
   renders it as text only. (c) No `supersedes` column (L5): a correction is the same check recorded again, whose latest result counts.

## Revision 3: the second review (2026-12-22)

1. **The latest result of a check is decided by the order of recording** (the id), never by the time the client gives. `observedAt` only feeds the
   window rule. A failure recorded after a pass makes the drill `failed` whatever time it carries; a pass recorded later corrects it.
2. **Clock tolerance of 30 seconds.** A client's clock is not the leader's: an observation up to 30 seconds before the start of the failover or before the
   end of the restore still counts (a read inside the tolerance counts as at the start, duration 0); earlier than that it is outside the window.
3. **A group ends its episode as `groupGone` only after it was missing from the topology in two consecutive rounds**, so a group that is briefly absent
   from one read of the catalogue keeps its episode.
4. **A shortage that was already there when the failover started** (`preExisting`) is included in `redundancyRestored` and in `toRedundancyRestored`: the
   time counts the earlier shortage too. The milestone, the console and the guide say so.
