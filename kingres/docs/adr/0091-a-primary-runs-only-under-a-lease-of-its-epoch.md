<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0091: A primary runs only under a lease of its epoch

- Status: Proposed. The grantor, the lease manager and the model test are built; the wiring (role files, promotion, rebuild, join, bootstrap, the operator's command) is not.
- Date: 2026-12-27
- Source: GitHub issue 120 and two reviews of earlier fixes; changes the lease protocol of [ha-phase5-part2.md](../design/ha-phase5-part2.md) and [ADR 0021](0021-failover-in-kingresd.md).

## Context

A server that was failed over and comes back could start its old primary writable. A lease alone cannot prevent it: a grantor grants any caller once the lease of the current holder has run out. Ordering histories by the catalog term is too weak: the term is one number for the whole cluster, a restore lowers it, and nothing records it on a majority at the moment of a promotion.

## Decision

Every shard group has an **epoch**.

- A primary data directory keeps its epoch in its role file. A grantor keeps `(epoch, owner)` of every group. The record never goes down and is not removed by a release or a transfer.
- A lease request for a data directory carries its epoch. A grantor refuses a lower epoch than its record, and an equal one from another owner. A request that guards no directory (`noData`: the fence holder and the holder-to-be of a failover) is judged by holder alone, and nothing is started or promoted under such a lease.
- **A directory is started, and keeps running, as a primary only under a majority lease won at its epoch.** A directory with an epoch waits for that lease at every start, whatever the cached topology says.
- A promotion, after the fencing: the holder-to-be reads the highest record from a majority, has a majority record the next epoch with itself as owner, writes it into its role file (flushed), and only then calls `pg_promote`.
- A primary whose renewal reaches no majority and meets a higher epoch is stopped at once, enforced or not, and stops asking for twice the lease time, so that the grants it still collects run out.
- A grantor writes its record to stable storage (file and directory flushed) before it answers.

### Why it holds

A promoted primary had its epoch `e` recorded by a majority before `pg_promote`. Records only go up. Any later majority shares a grantor with that one, which refuses every epoch below `e`, and `e` itself from anyone else. So no directory that existed before the promotion can get a majority again. The check is the grant itself: nothing can change between checking and granting.

- **Two candidates for one epoch:** each grantor records the first owner and refuses the second, so at most one has a majority.
- **A candidate that read the maximum from a minority:** the earlier promotion is on a majority, which every majority of the candidate meets; it is only refused.
- **A delayed request after a release:** the release removed the grant, not the record. A request does not outlive a restart of its receiver.
- **The model** (`internal/lease/model_test.go`) runs the real manager and grantor for 2, 3 and 5 servers with failovers and crashes at each step, rollbacks, adoption, the operator's claim, joins and removals, lost grant files, catalogs that go back and 0.5.x servers. It checks: never two running primaries, never a start on an older history, and a cluster with all servers back serves or names why not and recovers by the operator's claim.

### A grantor without a record

A grantor that was opened without a file abstains for a group it has no record of: it counts a request only when the caller already holds a majority lease at that epoch (`held`) or takes the epoch by an explicit decision (`claim`). An empty directory never means "new". Two explicit acts end that state:

- **A new cluster:** the bootstrap declares it.
- **A change of the members:** before it takes effect, the highest records of a majority of the old set are written into every server of the new set (a joining server included). A majority of the new set then still has every record. Without this a cluster that grows from one server would never get a majority again (found by the model). One server is added or removed at a time.

A one-server cluster grants itself as before, whatever its files say.

### Claims: a new epoch without a promotion

One mechanism serves the activation, a new group, the rollback after an epoch was taken and the operator. A marker in the lease directory makes the next round raise the epoch of the directory and ask with `claim`. **A claim is good for one state of the group:** it names the highest epoch that existed when it was decided, and is void when anything newer exists. A claim that was not used can therefore never take the group after a later promotion.

### The operator's way out

A majority is not always enough: X took epoch `e+1`, and is gone for good with no other usable standby. The old primary is below the record for ever. `kingresd -take-epoch -group <n> -accept-data-loss` (with `kingresd` stopped; audited) reads the highest epoch from a majority and writes the claim. The directory then gets a higher epoch than X ever had, so X can never take the group back. The same command serves a lost grant file (a claim counts at a grantor without a record). It does not lower the majority: a two-server cluster with one server gone for good stays down, as before this decision.

### After a promotion that did not finish

The epoch may be recorded and `pg_promote` not have run, or not be known to have run. Only the server of X can say: its data still has `standby.signal`, or a new timeline.

- X answers: the failover goes on (the same or the next epoch for X), or is rolled back. The rollback takes a new epoch for A on the proof that X is still a standby, never on a timeout. That epoch also keeps a late `pg_promote` on X from ever getting a lease.
- X does not answer: nothing proves it. The group waits, or the operator takes the epoch and accepts the loss.

A rollback before the epoch was taken changes no epoch: A starts again on a normal majority.

## Activation

The rule of a group is on once its epoch is above 0 on a majority. A running primary that holds its lease takes epoch 1 when every member runs 0.6.0 and the group has a standby; never while a failover or a hand-over of the group is under way, and never for a group whose primary is down.

- A server that is away during the activation keeps epoch 0 in its directory and is refused when it returns: the activation is on a majority.
- A stale directory left by a failover under 0.5.x is refused the same way, once the current primary has taken epoch 1.
- Before the activation the protection is that of 0.5.6. Nothing protects a failover that happened under 0.5.x against a return before the activation.
- A promotion before the activation (a rolling upgrade) takes no epoch and works as before.

**No downgrade of a single server after the activation.** A 0.5.x server sends no epoch, so grantors that have one refuse it and it gets no lease. That is also what keeps a returning 0.5.x server from starting. The upgrade notes must say this.

## Backup, restore and copies

The epoch is in the role file (beside the data directory, not in it) and in kingresd's lease directory. A restore of the database changes neither, whatever it does to the catalog term. The wiring must keep these rules:

| Case | Rule |
|---|---|
| Restore in place of a cluster or a table to an earlier time | The role file keeps the epoch of the directory it had; a restore that writes a new role file copies it |
| A restore that puts a group's primary on another server | That is a promotion: it takes a new epoch |
| A data directory or volume copied to another server | The equal epoch belongs to another owner: refused |
| A volume or lease directory rolled back by a snapshot | Its epoch is older than the majority's: refused |
| A clone into a new cluster | New records; the first request records the epoch it carries |
| Rebuild of an old primary into a standby | Proved by the epoch: the directory's is below the record (catalog term only while both are 0) |

## Readers of the lease files

`grants.json` is read by the grantor alone; it gains `epochs` and `blank`, which 0.5.x ignores. The fence marker is read by the watchdog; `enforced.json`, `topology.json` and the markers by the lease manager and the start of `kingresd`; `lease.json` of an instance by its watchdog. No bucket, credential or ledger code reads any of them.

## Groups without standbys and single servers

They are never activated, their epoch stays 0 and they behave as before. A group that lost its last standby after it was activated keeps its epoch: its primary then waits at a start for its lease, which in a cluster of several servers needs a majority. That is one new way to stay down, accepted here because the directory may be the superseded one.

## Consequences

- A rolling upgrade keeps working: 0.5.x grantors ignore the new fields.
- A server that joined, or lost its grant file, does not count for a group until it has heard the holder. With another server down the group can wait for that.
- A held primary is named by the alert `primaryHeldBack` (server, group, reason); none can be stored while the map group's primary is the held one.
- Separately from the epochs, a directory with the mark of an unfinished copy, or a standby without `standby.signal` or `recovery.signal`, is never started.

## Alternatives considered

- **A confirmation before the lease is asked for** (claims, cached catalogs and member lists of the other servers, declarations of lost servers). Built and reviewed twice. It failed three ways: a declaration left over from an earlier hold, an adoption that skipped the check, and a catalog term that a restore lowers. Each needed its own patch, and the check was not atomic with the grant.
- **Trusting a majority of grants alone:** the fault of issue 120.
- **The catalog term as the order, checked by the grantor:** one number for all groups, lowered by a restore, and the grantor's copy of the catalog can be long behind.
