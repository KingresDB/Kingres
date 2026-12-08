<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0077: A transfer that a secret paused before its copy goes on by submitting the prepare task again

- Status: Accepted (decided on the recommendation of the implementer, as the owner allowed for 0.4.0)
- Date: 2026-12-08
- Source: design section 27.7 ("A running transfer"); the cluster test `TestLiveSecretsAPausedTransferGoesOnWhenTheKeyIsBack`; ADR 0067 (the shared credential store).

## Context

A step of a live transfer that cannot open its secret pauses the transfer (`credential_missing` or `binding_mismatch`); the keeper takes it back to the state it left when the secret opens again. Two gaps showed in the cluster test of the paused transfer:

1. After the key came back, the transfer stayed paused. The keeper did look at it, but `ResumeOpened` threw away the reason why a secret still did not open, so nothing in any log said so. The reason, once shown, was that the secret was not on the server any more: a server that starts while its key file is missing moves its sealed files aside (`Local.Start`, design 4.3a A.1, so that the leader can push them again from a holder), and with no other holder the files stayed under their `.unreadable.<stamp>.aside` names after the same key was put back. Nothing took them back.
2. Even when the secret opened, the resume only wrote the old state back. A transfer that is `ready` or `preparing` is driven by the task `transfer.out.prepare`, and that task had failed with the step that could not open the secret. Nothing drove the transfer after the resume: it would have stayed `preparing` for ever. (`copying`, `streaming` and `waiting_target` have no task; the keeper drives them.)

## Decision

1. **The keeper submits the prepare task again.** `Resume` of a transfer whose `pausedFrom` is `ready` or `preparing` also writes `redrive: true` in the progress of the record, in the same statement. A step of the keeper (`RedrivePrepare`, run after the resume in the same pass) lists the `ready` or `preparing` transfers that carry the mark and submits `transfer.out.prepare` for each, with the submit of the start of a transfer. The mark is removed once the task is submitted.
2. **Why this is safe.** A pause is only made by `Open` of the run, before the step has done any work, and only the prepare task can pause a transfer in these states (the cutover, finish and failover-slot tasks are not in the 0.4.0 contract, and an abandon is not a pausable state). The steps of the prepare are record driven: every object is recorded before it is made and a run skips what exists (rule R13), `prepare.recheck` already accepts `preparing` ("a run that is repeated"), and `prepare.roles` moves to `preparing` from `preparing`. A new task therefore goes on from the step that paused, whether that was `prepare.roles`, `prepare.source` or `prepare.push`; the step flag NonIdempotent only guards a step that a crash left running inside one task, and the failed task is gone. An error inside a step after its `Open` (a part of the step done) is not a pause and keeps failing the task as before.
3. **`ready` is pausable.** `prepare.roles` opens the secrets while the transfer is still `ready`; a missing key there used to fail the task and leave the transfer `ready` with no driver. It is now paused and redriven like the others.
4. **No double submit, and a leader change is safe.** The task engine allows one unfinished task per transfer (`ErrSubjectBusy`, mapped to `ErrBusy`): two passes, or a pass while the task that paused the transfer is still ending, cannot submit twice, and a busy answer keeps the mark for the next pass. The mark is in the system database, not in memory, so a new leader goes on where the old one stopped. The pass runs in the job of the keeper, which runs on the leader only.
5. **Files moved aside come back with their key.** `Store.RestoreAside`, called by `Local.Start` when the key is present, renames an aside file back to its own name when that place is empty and the current key opens the file (the newest copy first). A file that a new key cannot open, or whose place a pushed copy took, is left alone.
6. **Visibility.** A paused transfer whose secret still does not open is logged once per change of the reason (`a transfer that a secret paused stays paused`), not at every pass.

## Consequences

- A redriven prepare that fails for another reason ends the transfer as `failed` (the existing `PrepareFailed`); one that fails before any step (a transient error of the recheck) leaves the transfer `preparing` with no task, and the administrator abandons it. The mark is not repeated, so a permanent cause does not loop.
- No REST shape changes (the state and detail values are the same), so `kingres-cli` is unchanged.

## Alternatives considered

- **Pause the task instead of failing it** (`task.Pause`, then resume the task). Not chosen: a paused task holds the subject of the transfer, so an abandon of the paused transfer would be refused as busy until the task is cancelled; it also needs a second watcher over the paused tasks.
- **Fail the transfer when a secret is missing during the prepare.** Not chosen: the design says paused, not failed, and the work already made on the groups would be thrown away for a key that comes back.
