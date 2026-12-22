<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0089: A recovery drill report keeps service recovery, restored redundancy and data verification apart

- Status: Accepted (owner decision of 2026-12-22 that issue 118 is built in 0.6.0; the details are the implementer's recommendation, routine choices of the design)
- Date: 2026-12-22
- Source: GitHub issue 118; design [recovery-drill-report-issue118.md](../design/recovery-drill-report-issue118.md); builds on [ha-phase5-part2.md](../design/ha-phase5-part2.md) and [backup-restore-phase22.md](../design/backup-restore-phase22.md).

## Context

After a primary is lost the service works again, the requested redundancy is restored and the data are verified at three different times. The product records the first (failover task and events) but not when redundancy came back (only a late alert), cannot see what a client saw, and a verified backup is easily read as a tested restore.

## Decision

1. The leader's standby check records **redundancy episodes** (`kingres_cp.redundancy_episode`, migration 0065): opened at the first check that sees fewer streaming standbys than requested, closed when the count is back. The resolution is the check interval and every report states it. An unreachable primary changes nothing.
2. An automatic failover records `detectedAt` and `silenceSeconds` in the run options; a manual one has none and the report says unknown.
3. What only a client can know (first read, first write, last confirmed transaction, data and application checks) is recorded by an operator as an **external observation** (`kingres_cp.recovery_observation`, migration 0066; `POST /recovery/observations`, role `kingres_ops`, append only, audited, bounded). Missing evidence stays `unknown`; no time is invented or derived from a task end.
4. `GET /failover/reports/{reportId}/recovery` returns per group a milestone timeline, durations against one stated reference, and a separate redundancy block (requested, lowest, degraded since, restored at, seconds degraded, open alert, outstanding action). `GET /replication/redundancy-episodes` lists episodes; metrics expose the degraded seconds per group.
4a. Rules added after the independent review (design, "Revision 2"): subject ids are canonical and the cap is taken under a lock; a client read or write needs an explicit `pass` or `fail` and, on a failover, its group; only observations inside the window of the subject count (a read before the failover started, a check before the restore finished do not); an episode ends when nothing is requested or its group leaves and is then never attributed to a failover; the detection time is taken where the silence is measured; the requested count is the replica count, as for the alert.
5. `GET /backup/restores/{restoreId}/drill` and `GET /backup/restore-drills` report the requested recovery point, the restored point, the last confirmed transaction, verification and application checks, and a status `untested`, `inProgress`, `passed`, `completedUnchecked` or `failed`. A verified backup alone is `untested`; a completed restore without a passed data or application check made after it finished is `completedUnchecked` (a last confirmed transaction alone never passes it).
6. Everything is read-only except recording a note. The product does not run drills and does not claim an outage duration or a recovery point objective.

## Consequences

- One exportable report per failover and per restore, with the three claims apart.
- Episode resolution is 10 s by default; a shorter shortage between two checks is not seen and is not claimed.
- Additive REST (five operations, schemas), two tables, one metric family; CLI, console and MCP catalog follow.
- Observations are trusted as written by an authorised operator; they are labelled `external`.

## Alternatives considered

- **Derive redundancy from the `groupUnderReplicated` alert**: it fires only after three checks and has no count. Rejected.
- **Treat the task end as service recovery**: the issue's own drill shows a transfer confirmed 8 s later. Rejected; each milestone has its own source.
- **A built-in client probe**: the product would then claim what it cannot see from a real client. Rejected.
- **Mark a verified backup as a passed drill**: the guide already separates a verified backup from a tried restore. Rejected.
