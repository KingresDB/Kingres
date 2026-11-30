<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0055: A live transfer is applied by kingresd through the router, and the outgoing direction is pushed first

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 24: live transfer of a database, in and out", decisions T-a to T-j; decided by the project owner on 2026-11-30, with one correction the same day (T-b)

## Context

Phase 24 moves a database live between KingresDB and another PostgreSQL, in both directions ([design](../design/live-transfer-phase24.md)). Nothing in KingresDB connects to
a server it does not control today; `postgres_fdw` and `dblink` are refused because they reach other servers around the router. PostgreSQL's own logical replication
cannot write into a table that is spread over several shard groups: the apply worker is a replica session that never reaches the planner where the router sits, and
the parent holds the partitions of one group only. A stream from another server is read by a replication connection whose role PostgreSQL cannot narrow to its own slot:
whoever holds the password of a `REPLICATION` role can drop, advance or create any slot of the group, among them the slot of a standby or of a bucket move. Each of the
choices below has a cost that the owner was told before deciding; the costs are in the Consequences.

## Decision

1. **Incoming: the applier of the control plane (T-a, method M2).** `kingresd` reads the change stream of the other server with one replication connection and one
   slot, and writes it through ordinary sessions, so the router sends each row to its group. The password of the source stays in the control plane. No database has to
   fit on one group and there is no long stop at the cutover. The throughput of one process is measured by the spike S1 before anything of the applier is built; if it
   fails, the owner decides again (several applier processes, or landing on one group for small databases). The methods M1 (land on one group, distribute at the end) and
   M3 (one subscription per group, filtered by bucket) are not built.
2. **Outgoing: push first, pull later (T-b corrected, T-i).** The owner first answered "pull first, push second" for T-b and "do not offer pull until push exists" for
   T-i, and settled the contradiction the same day: T-i stands and T-b's "pull first" is replaced. The outgoing direction is built and released as **push**: the owner
   saves a connection of the target, and `kingresd` creates the structure and one subscription per shard group on the target, observes them, sets the sequences and runs
   the comparison. **Pull** (the target's administrator runs printed statements and enters the comparison) stays designed, is built after push and is not offered until
   push exists: its two REST operations are not in the contract until then and `mode: pull` is refused (422 `mode_not_available`). No person outside the cluster is
   handed a replication login. Whether pull ships in the same release is left open.
3. **The other side's versions: PostgreSQL 15 to 19 (T-c)**, in both directions, each tested both ways on both KingresDB majors; an older server is refused with a message
   that says which versions are supported.
4. **Structure changes on the source are detected, stopped and reported (T-d).** The stream is compared with the structure read at the start; a difference stops the
   transfer with the table named and an alert, and the administrator restarts it. Nothing is installed on the source, and no freeze is asked or promised.
5. **User-made publications and subscriptions are watched, with alerts only (T-e).** The keeper lists logical slots that are not KingresDB's own, shows the WAL they hold,
   raises a warning above the limit of the transfers' own slots and never drops a slot it did not make. No statement of a user is refused.
6. **Failover-safe slots are off by default, with an administrator switch (T-g).** A cluster setting, off by default, that an administrator can switch on; a task then prepares
   the standbys of every group one at a time with a reload and never a restart (a database name in the connection to the primary, `hot_standby_feedback`,
   `sync_replication_slots`, and `synchronized_standby_slots` on the primary). With it off a failover of a group ends an outgoing transfer.
7. **Bucket moves are refused during an outgoing transfer, with a way to end the transfer (T-h).** A manual move, split, rebalance, schema move, drain or removal of a server
   on a database with an active outgoing transfer answers 409 `transfer_in_progress`; a request with `endTransfers: true` and a confirmation abandons the transfer in the
   same decision and then proceeds. The automatic rebalance skips the database and reports it. The move code of the sharding extension is not changed.
8. **The bound on the remote role is not weakened (T-j).** The structure of an incoming database is created, and the rows are written, as the user who asked, never as the service
   account ([ADR 0027](0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md)). If the test V4 shows that the router does not carry the requesting role from
   the service's session, the incoming direction waits until another way to write as the user is found and proven; the outgoing direction does not depend on it.
9. **The release (T-f): both directions together, after phase 22.** One release carries both; phase 22 ships first (as the first item of the release after 0.3.0), and phase 24
   follows it. The release number is not named.

The decision also answers the question B-d of phase 22: another PostgreSQL as a backup target means a continuous copy of a database, which is the outgoing push transfer;
phase 22 has no such repository.

## Consequences

- **Push means KingresDB keeps a login of a server it does not control.** It is sealed in the credential store on every server of the cluster, so that a new manager leader
  resumes without a person; a compromise of a server that also yields the key of the seal yields that login. The login needs the right to create tables and subscriptions on
  the target (membership of `pg_create_subscription` from PostgreSQL 16; a superuser on 15, which the console says). The console states this before the connection is saved,
  recommends a role that is not a superuser, and a connection may be marked single-use so that it is deleted with its secret when the transfer ends.
- **Push does not remove the replication password from the other side.** The subscriptions that `kingresd` makes on the target hold the connection string of the replication
  role, readable there by the target's superusers and written to the target's WAL and backups. The role's life, address list and connection limit are bounded and it is removed at
  the end, and the cluster detects, but cannot prevent, a dropped or advanced slot. This is the residual risk of T-i, said plainly in the console and the guide.
- **The outgoing direction needs a stored login of the target until pull exists.** An administrator who cannot give one has no outgoing transfer.
- **An abandoned push removes what it made, in a fixed order**: the slots on the groups, then the subscriptions on the target; the tables it created hold a copy and are left and
  listed unless the abandon asks to remove them, and then only tables that still carry the transfer's marker are dropped. If the target is unreachable the abandon still ends
  on the cluster side and lists what is left.
- **M2 is the most new code**: a decoder of the change stream and an applier that must be proven correct, and a speed that is the speed of one process. If S1 fails, landing on one
  group stops the application for as long as the rows take to spread and needs the whole database on one group.
- **A transfer of days can be interrupted by an operation the administrator chooses**: a rebalance is held until the administrator ends the transfer or waits; nothing ends a
  transfer without a person deciding.
- **A failover ends an outgoing transfer unless the administrator switched on failover-safe slots.** With them on, a standby that is down or being rebuilt can stall the stream of its
  group until the list is updated, and a long query on a standby can delay clean-up on the primary.
- **Both directions in one release** means one announcement and one review and a date set by the larger incoming part. A failed V4 delays the incoming direction and with it the
  release unless the owner decides at that time that the outgoing direction ships alone.
- The user's own publications and subscriptions keep working; a forgotten slot is found by an alert and not prevented.
- A departure from ADR 0027 is recorded by the design (a live transfer has a switch of its own, `liveTransfer.enabled`, and a transfer that lasts days survives a change of the
  manager leader through its record and the credential store); the bound of ADR 0027 on the role that writes is kept (decision 8).
- Needs verification, each by a named test of the design: that an apply worker cannot write into distributed tables (V1), that the router carries the requesting role (V4), failover-safe
  slots on both majors (V5), the throughput of the applier (S1), and the rights of a push login on targets 15 to 19 (V12).

## Alternatives considered

- **Land on one group with a native subscription, distribute at the end (M1).** The least new code, but the whole database must fit on one group, the password of the source is stored
  on every server, and the application is stopped for a time that grows with the size of the data. Not chosen; kept only as the fallback if S1 fails.
- **One subscription per group, filtered by bucket (M3).** Uses PostgreSQL's own machinery, but needs PostgreSQL 15 or later on the source, loads it once per group, stores the password on
  every group, needs a hand-built filter for every key type, and forbids rebalances for the length of the transfer. Not chosen.
- **Pull first, push second** (T-b as first answered). A person on the other side holds the replication password and runs the statements; the final comparison depends on a person.
  Replaced by the owner's correction; pull is built after push.
- **Pull only, or push only.** Pull only keeps the target's password out of KingresDB but hands a replication login to a person; push only is one path but pull was wanted later. Not chosen.
- **Older sources from 12, or only version 17 and later (T-c).** Older sources add tests of versions their own project no longer fixes; only 17 and later leaves many real sources
  out. Not chosen.
- **Ask for a promise of a freeze, or install a guard on the source (T-d).** A promise nobody can enforce gives a false sense of safety; an event trigger changes the source, which the design
  never does. Not chosen.
- **Restrict `CREATE PUBLICATION` and `CREATE SUBSCRIPTION` to administrators, or do nothing (T-e).** Restriction takes features away from existing users and must follow every PostgreSQL
  version; doing nothing finds a forgotten slot only when the disk is nearly full. Not chosen.
- **Never, or always, prepare the standbys for failover-safe slots (T-g).** Never leaves long transfers fragile; always changes every cluster's standbys by default, which the rule against
  changing running instances by themselves argues against. Not chosen.
- **Always end an outgoing transfer on a rebalance, or build a hand-over into the sharding extension (T-h).** The first can lose a transfer of days by one click or an automatic job; the
  second changes the most delicate code of the product and adds a long design and test effort. Not chosen.
- **Create the structure as the service account if the test fails (T-j).** It works without more code, but a hole in the filter becomes a hole with full rights, which ADR 0027 refused. Not chosen.
- **Outgoing first, then incoming; or live transfer before backup (T-f).** An early outgoing release, or earlier transfers while the missing backup stays the largest production gap. Not chosen.
- **A patch of the PostgreSQL core so that a replication login can touch only its own slots.** It would remove the residual risk of push but breaks the rule of no core patch
  ([ADR 0001](0001-thin-fork-with-extensions.md)) and is not planned.

Note of 2026-11-30 (ADR 0058): the release of this phase (T-f) is release 0.4.0: both directions together, after phase 22, and with phase 17 as the last item of 0.4.0 ([ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). The words "the release number is not named" above are replaced by that; no decision of this record changes.

Note of 2026-11-30 (the owner's correction of T-b, and what a focused review of the push parts found; no decision of this record changes): the owner's words of the correction, recorded in the owner's answers as `followUp.phase24-outgoing-order`, are: "Push first, pull later (recommended). It agrees with T-i: first kingresd connects to the target itself and pours the data in (no REPLICATION role is handed out), then pull. Replaces T-b 'pull first'." Decision 2 above rests on that correction. Two facts of it do not hold and are put back to the owner, so decision 2 stands as the owner decided it while these are open: the words "no REPLICATION role is handed out" are not true of a push, because the target's subscriptions hold the replication password in `pg_subscription.subconninfo`, readable by the target's superusers and present in the target's WAL and backups, and the `CREATE SUBSCRIPTION` text that carries it reaches the target's log (the question R-P24-1); and a push to a target of PostgreSQL 15 needs a stored superuser login, which the owner was not shown (R-P24-2), so until the owner answers a push target is PostgreSQL 16 to 19 only. Decision 8 and the release (decision 9) have a stated consequence: a failed V4 or S1 holds the whole of release 0.4.0 including phases 22, 23 and 17 unless the owner lets the outgoing direction ship alone or splits the release (R-P24-3). The design adds, without changing a decision: no task of this phase is in a failover exclusion; a passphrase file on every server is a condition of storing a connection; the abandon of a push drops the permanent tablesync slots of the target as well; a restore under a running transfer ends it loudly.

Note of 2026-11-30 (second round; the owner answered the three questions that the review of the push parts raised; no decision above is rewritten): **R-P24-1**, the outgoing direction is offered only to a server the owner trusts: the target's administrators hold the replication login (it is in the target's subscriptions, WAL and backups, and the text of `CREATE SUBSCRIPTION` reaches its log), the console and the guide say so before the connection is saved and at the start, and the administrator confirms at every start that the target is trusted (the acknowledgement `trusted_target`, audited); this accepts the residual risk of decision 2 and of the consequence "Push does not remove the replication password from the other side". **R-P24-2**, a push is made only to PostgreSQL 16 to 19; a target of 15 is refused, and no superuser login of an outside server is stored (decision 3 is read as 15 to 19 for a source and 16 to 19 for a push target). **R-P24-3**, the outgoing direction ships alone if the incoming direction is held up by its gating trials (V4, S1): decision 9, both directions together, is changed to both directions in 0.4.0 with the outgoing one shipping in 0.4.0 without the incoming one if either trial does not pass in time, so a failure there never holds phases 22, 23 or 17; this is the condition under which ADR 0058 point 7 (a split of 0.4.0) is taken for this phase.
