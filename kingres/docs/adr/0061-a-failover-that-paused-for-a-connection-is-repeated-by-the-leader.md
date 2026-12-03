<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0061: A failover that paused only because a node could not be reached is repeated by the leader

- Status: Accepted (decided on the engineer's recommendation under the owner's standing rule of 2026-11-30; the owner can reverse it)
- Date: 2026-12-04
- Source: [../design/ha-phase5-part2.md](../design/ha-phase5-part2.md) (the failover steps and the pauses after the point of no return), [ADR 0060](0060-a-vanished-server-is-failed-over-like-a-crashed-one-and-the-fix-ships-in-0-2-2.md), and the record of the kind test of phase 21 on PostgreSQL 19 (`kingres/deploy/test/chart/CLUSTER-TEST-RECORD.md` on the branch `p21-k8s`).

## Context

On a kind cluster a server vanished and the automatic failover started. It paused in the step "Make the catalog follow" with `promote_incomplete ... could not connect to node 6 (kdb-0:6433)`: name resolution failed for about 4 minutes, probably because a CoreDNS replica was on the lost node. When DNS and the node came back the task stayed `paused` for good. Scaling and the pod disruption budget stayed held until an operator resumed it.

What the code does today:

- A step that cannot go on and needs somebody returns a `PauseError`. The engine records the task as `paused`, releases the lease and keeps the reason as the detail. Nothing resumes a paused task of the failover class by itself. The loop of the automatic failover (`failover.Auto`) starts a task for a dead server and then waits for the unfinished one (`Unfinished` is true while a task is paused). The task engine claims only pending tasks and running tasks whose lease ran out.
- The operator's resume is the repeated request: `POST /api/v1/servers/{serverId}/failover` for the same server finds the paused task and sets it to pending in one transaction with the new options (`Service.resume`); the generic `Engine.Resume` does the same without touching the options. The step then runs again from its start. This is safe by design: each step records what it did, and `kingres.promote_node` answers "already" when the catalog already shows the promotion.
- The pauses of the failover kinds are of two sorts. After the point of no return the group is promoted and holds the lease, and the pause means "a catalog cannot be followed or read now": `promote_incomplete` after the wait for the new primary (`promoteNodePastPromotion`, `targetsPause`), and a catalog read that stays unavailable (`readCatalog`, `readPause`). Before it, and in the choice of a standby, the pause asks for a decision: a possible loss of data (`allowDataLoss`), no majority heard (`quorum_unavailable`), a lease that cannot be taken, a prepared transaction that is not the cluster's, a cluster secret that no node has (KS012, KS014), a refusal of `kingres.promote_node`, a catalog that does not show the promotion, and the bounds of `promote_node` (time, calls).

## Decision

1. **Only a pause whose cause is a connection that does not work is repeated automatically.** The step marks such a pause itself (`PauseError.Transient`); the engine records it with the prefix `[repeated automatically] ` at the start of the detail, which the operator also sees in `pausedReason`. Marked are: the pause of `targetsPause` when the error is `promote_incomplete`, a server that did not answer, or an instance that is not up; and the pause of `readPause` when the catalog is unavailable (`catalogUnavailable`). Every other pause is not marked and waits for the operator, however long it stands: a possible loss of data, a majority that is not heard, a fence or a lease in doubt, a foreign prepared transaction, a refusal, a catalog that does not show the promotion, the bounds of `promote_node`. A two-server cluster without majority is never repeated.
2. **The leader repeats it, and nobody else.** A loop (`failover.PauseRetry`) runs on every server and does nothing on a server that is not the manager leader. It looks at the paused tasks of the kinds `server.failover` and `replication.restorePreferredPrimaries` and resumes a marked one with `Engine.Resume`, which keeps the options of the run, and runs it in the background as the repeated request does.
3. **The repetition is bounded.** The first repetition is made 30 s after the pause was first seen, then the delay doubles up to 5 minutes. The loop stops after 12 repetitions or 30 minutes since it first saw the task paused for such a cause, whichever comes first. The 4-minute outage of the kind test needs about four repetitions. The counts are kept in memory: a new leader starts again, which is safe because a repetition of such a pause cannot do harm; the bound exists so that a cause that does not go away is shown to the operator, not to protect the cluster. Pauses of one task that follow each other share one bound while the task keeps pausing within the window.
4. **Each repetition and the end are recorded.** Each repetition is an audit event `autoFailover` (actor `system`, with the task, the server, the number, the limit and the reason in the details; no new action name, so the REST contract does not change) and a log line. The alert `failoverBlocked` that the step raised when it paused stays raised until the step ends well, as before. When the repetitions end, the text of that alert says so (the number and the time), one audit event with `retry: ended` is written, and the task stays paused for the operator.
5. **The operator's resume still works at any time.** The repeated request resumes a paused task as before and replaces its options; it does not wait for the loop. If the operator resumes in the same moment as the loop, the task is resumed once (the second resume finds it not paused and is ignored). Cancelling the task ends it, and the loop forgets it. After the loop gave up, a task that the operator resumed and that pauses again for a connection is not repeated again until its count is forgotten (a window without such a pause).
6. **No change of the REST contract.** The loop uses the task table and the engine; the detail text with its prefix is already part of `pausedReason` and `Task.detail`.

## Consequences

- A failover that paused only because DNS or a node was away for a few minutes completes without an operator; scaling and the disruption budget are released.
- A cause that stays for longer than 30 minutes still needs an operator, who is told by the alert and the audit event.
- The detail of a transient pause starts with a fixed prefix that code reads. The prefix is part of the contract between the step and the loop (`task.TransientPausePrefix`) and is tested.
- The count is lost when the leader changes, so the longest total wait is 30 minutes per leader. Not stored on purpose: a stored count would need a migration for no safety gain.
- The map group failover (kept in a journal by the candidate's server, `internal/failover/mapgroup`) and the other task kinds (upgrade, rebalance, import) are not covered. Their pauses are rarely connection pauses; they can be added with the same mark if the cluster tests show a need.
- **[Needs verification]** on a cluster: that the repeated step ends the pause when DNS returns. The host tests cover the marking, the loop, the bounds and the race with the operator; the proof against a real network fault is proposed in the work log.

## Alternatives considered

- **Retry inside the step for longer.** The step already waits (`WaitBound`, `CatalogReadWait`); a longer wait holds the lease and the engine's run for the whole outage and has no end visible to the operator. Not chosen.
- **Repeat every paused failover task.** It would repeat decisions that need an operator, such as a possible loss of data or a missing majority. Not chosen.
- **Store the count in the task row.** It survives a leader change but needs a migration. Not chosen.
- **A new audit action or alert kind.** Both are enumerated in the REST contract, whose numbers are coordinated. Not chosen; the existing `autoFailover` event and `failoverBlocked` alert say enough.
