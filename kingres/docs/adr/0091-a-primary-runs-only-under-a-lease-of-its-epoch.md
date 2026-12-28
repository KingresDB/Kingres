<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0091: A primary runs only under a lease of its epoch

- Status: Accepted (owner decision of 2026-12-28). Built: the grantor, the lease manager, the model test and the wiring in `kingresd` (role files, activation, promotion, rollback, rebuild, restore, changes of the members, the operator's command). Run on a cluster of three servers in Docker with a killed, a frozen and a restarted server. The operator's command was run on a Kubernetes test cluster (kind, three servers, local storage, PostgreSQL 19) by the procedure of the operator guide, with the chart (an ordinary group and the map group, including a refusal and a claim that ran out) and with the operator (an ordinary group); not with network storage.
- Date: 2026-12-27
- Source: GitHub issue 120 and three reviews of earlier fixes; changes the lease protocol of [ha-phase5-part2.md](../design/ha-phase5-part2.md) and [ADR 0021](0021-failover-in-kingresd.md).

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

A data directory whose role file says primary and that still has `standby.signal` (a promotion that ended between the role file and `pg_promote`) would start as a standby: it is not a primary for epochs and leases, a fence still stops it, and `kingresd` makes its role a standby again when no promotion is under way.

A promoted primary had its epoch `e` recorded by a majority before `pg_promote`. Records only go up. Any later majority shares a grantor with that one, which refuses every epoch below `e`, and `e` itself from anyone else. So no directory that existed before the promotion can get a majority again. The check is the grant itself: nothing can change between checking and granting.

- **Two candidates for one epoch:** each grantor records the first owner and refuses the second, so at most one has a majority.
- **A candidate that read the maximum from a minority:** the earlier promotion is on a majority, which every majority of the candidate meets; it is only refused.
- **A delayed request after a release:** the release removed the grant, not the record. A request does not outlive a restart of its receiver.
- **The model** (`internal/lease/model_test.go`) runs the real manager and grantor for 2, 3 and 5 servers with failovers and crashes at each step, rollbacks, adoption, the operator's claim, joins and removals, lost grant files, catalogs that go back and 0.5.x servers. It checks: never two running primaries, never a start on an older history, and a cluster with all servers back serves or names why not and recovers by the operator's claim.

### A grantor without a record

A grantor that has no records abstains: for a group it has no record of, it counts a request only when the caller already holds a majority lease at that epoch (`held`) or takes the epoch by an explicit decision (`claim`). An empty directory never means "new". Its answers do not count in the reading of the highest epoch for a promotion, a rollback or the activation; they count for the operator's command and in a cluster of one.

**An upgrade is not a lost file.** A server of 0.5.x may have no `grants.json` at all (the file is written on the first grant, and no lease runs without the internal API), so the missing file cannot tell. A marker outside the lease directory (`<data-dir>/lease-epochs`) is written with the first file of 0.6.0: a member without the marker is upgraded and has lost nothing (no epoch existed before), so its grantor counts; with the marker, a missing file is a lost one. If the whole data directory is lost the server is not a member and has to join again.

**A change of the members** ends the abstention: before the new set takes effect, the manager leader reads the highest records from a majority of the old set and gives them, with the new list of members, to every server of the new set (`POST /lease/learn`). A majority of the new set has to take them, and a joining server has to in any case. A majority of the new set then still has every record; without this a cluster that grows from one server would never get a majority again (found by the model). One server is added or removed at a time. When the old set has no majority (a dead server is removed from a cluster of two) the records of the remaining servers are used: the operator's removal of the server is the decision.

A grantor that lost its file and was not told again records the epochs from the other servers once enough of them answer with their records: any set of them that every earlier majority must meet (all the others in a cluster of two, two of the two others in a cluster of three). An add that fails takes the new server out of the list again, so that a cluster of one does not wait for a server that never joined.

A server that leaves the cluster or is reset forgets every record, so that the higher epochs of one cluster never reach the next.

**A one-server cluster** grants itself as before. That needs both a list of one member and a directory without an epoch: a server whose cached list is old asks the list it was last told (`members` in `grants.json`), and a directory with an epoch was once in a larger cluster. What cannot be told apart is a snapshot of a whole server taken while it was still alone and started again after others had joined; that was so in 0.5.x as well.

### Claims: a new epoch without a promotion

One mechanism serves the activation, the rollback after an epoch was taken, a restore and the operator. A marker in the lease directory makes the next round ask for a higher epoch with `claim`. The marker remembers the epoch asked for; **the role file gets it only after a majority has granted it**, and nothing starts before that, so a claim that is refused or expires leaves the directory as old as it was. **A claim is good for one state of the group:** it names the highest epoch that existed when it was decided, and is void when anything newer exists. A claim that was not used can therefore never take the group after a later promotion. It also lives only 15 minutes; in every round, also after it was first asked, it waits while another server holds a running lease of the group and is void once that server renewed it after the decision (only `-overrule-running-primary` passes this); while it waits or after it is dropped, the reason is shown with the held primary. The one exception to the life of a claim: a claim whose epoch a majority has recorded for this server, and that only could not be written to the role file (a crash, a failed write), goes on when it is found, however late, unless another server holds a lease; no other directory can get the group below that epoch. While too few servers answer to tell, it is kept and not asked for. One case stays for the operator, and it is safe: a claim that only a minority granted, whose records make those grantors refuse the previous owner (take the epoch on the owner if it cannot get a majority from the rest).

### The operator's way out

A majority is not always enough: X took epoch `e+1`, and is gone for good with no other usable standby. The old primary is below the record for ever. `kingresd -take-epoch -group <n> -accept-data-loss` (it refuses while the recorded owner holds a lease, unless `-overrule-running-primary` is given; with `kingresd` stopped, on the server whose instance is to be the primary; audited as `takeGroupEpoch`) reads the highest epoch from a majority and writes the claim. The directory then gets a higher epoch than X ever had, so X can never take the group back. It does not lower the majority: a two-server cluster with one server gone for good stays down, as before this decision.

### A retake and the mark of a hand-over

A switchover that stopped the old primary leaves `lease/relinquished.<group>`, and a server with that mark asks for no lease. A retake ends the mark itself, or the claim it writes would wait for ever. It does so only when every other server answers that it promoted nothing and a majority records the owner of the epoch, while no hand-over of the group runs on the server, and only if the mark is the one that was read before those questions. The order on disk is the claim, the wait marker, then the removal of the mark, so a `kingresd` that ends between them is held and asked again. The start still needs the lease of the claimed epoch from a majority.

**The candidate that took no epoch.** A switchover whose candidate dies after the old primary was stopped and before it takes the epoch leaves the mark with no newer epoch anywhere. The task fails at its promotion step, so it is not rolled back, and the held server refuses the state and the resume call. The leader, with no failover of the group unfinished and after the same grace, asks such a server to take the group again. The server ends the mark when the epoch a majority records is still its own (nobody took a newer one, so no `pg_promote` ran) and no hand-over runs on it, in the order above, and asks for its lease with that epoch. A candidate that wakes up late has to take the next epoch from a majority first: it either does so before the old primary has its lease, which then stays held, or it gets none while the old primary holds the lease. Two writable primaries are not possible in either order.

### After a promotion that did not finish

The new epoch may be on a majority, or only on some servers, while `pg_promote` has not run. The old primary is then below the record at some grantors; with every server up it may still get a majority, with one more server down it may not.

- **The candidate lets go.** Its adoption of the group (the lease it took for the promotion) ends when the task ends unpromoted: by the release call, or, when nothing can tell the candidate, after 2 minutes without a call of the promotion. An unfinished promotion is stopped and made a standby first, and the adoption is never dropped while a promotion holds the lifecycle lock of the instance or once the instance is promoted. A lost or refused lease also stops an instance whose directory says primary and still has `standby.signal`, which a `pg_promote` under way may be.
- **A promotion that may still be pending.** `pg_promote` that ran out of its time has been sent, and an instance that is still in recovery can be promoted a moment later. So a directory whose role file says primary is shown as a standby to nobody, and a bootstrap of the map group that is given up after its promoting call stops the instance first (the postmaster forgets the request when it starts), looks for `standby.signal` and makes it a standby, or refuses the give-up.
- **Retried:** the failover calls the promotion again, which takes a newer epoch.
- **Rolled back:** the leader asks the candidate; only when it shows its standby in recovery does `POST /failover/resume` name it (`unpromoted`), and the old primary claims above its epoch. A candidate whose `pg_promote` is still running loses its lease by the same act and is stopped.
- **Left alone** (the task ended, the leader changed): the repair of switchovers sees a primary that is held by the epochs (`epochHeld`) on a server that still answers, and does the same with every server that shows a standby in recovery.
- **Left alone and held back.** A primary whose server cannot read its catalog (the old primary of a failed hard failover that came back) answers neither `/failover/state` without the fence of a task nor `/failover/resume`. The leader therefore compares the records: when a majority has an epoch of the group for another server than the catalog primary, and no unfinished failover has had the group for 60 seconds, it calls `POST /failover/retake` on that primary with the group, the last failover task and that epoch. A failed task is no proof that nothing was promoted, so the server itself establishes it at that moment:
  - it asks the owner of the epoch with `GET /failover/unpromoted`. The owner answers under its lifecycle lock, which a promotion holds from its first check to the end of `pg_promote`, so an owner that is stopped inside a promotion, or busy with one, gives no answer. A clear answer means: no promotion holds the group, every instance of the group there is a standby by its role file, runs and is in recovery;
  - the answer carries the system identifier and the timeline, which must be those of the primary here (a standby that was promoted is on a higher timeline). Every other server that answers must not show a promoted or newer copy;
  - the epoch must still be the one the leader saw, and nothing newer may appear while the owner is asked. An old or repeated request does nothing, and two leaders in turn end in one claim. The task number is only logged: the epoch decides.

  Then the claim is written as above. A promote call of the old task that comes later cannot run `pg_promote`: the grantors refuse its epoch while this primary holds the lease (and the claim is void if that call took an epoch first), and the call checks that it holds the lease right before `pg_promote`. Without a clear answer of the owner the primary stays held. For the map group the loop that ends a hold nothing owns does it when the hold carries a hand-over marker. **A hold of the map group by the epochs alone does not end by itself**: the operator takes the epoch.

  **A server that gives no answer.** The owner of the top epoch is not the only one that can have promoted. A has epoch 4; B took 5, was promoted, acknowledged writes, its task failed and B went down; a later attempt on C took 6 and did not promote. C answers "nothing promoted" and B is silent: taking the group back on C's word would lose B's writes. So a silent server is passed over only when the top epoch is exactly one above the epoch of the directory here and a majority of the members (not only of those that answer) records the same owner at that epoch: two servers can hold a record of one epoch number, one on its own grantor only, and only the one a majority records can have promoted. Otherwise every other member has to answer clearly, and a primary that cannot get those answers stays held, with a reason that names the silent server. A member that answers that it keeps no instance of the group counts as answered; a silent one never does. The same holds for `POST /failover/resume`: the request lists the servers that show a standby (`unpromoted`) and those that keep no instance (`noInstance`); when the epoch is not taken back the call fails, the hand-over marker stays and the call is repeated. The price is that a failover that was repeated (each attempt takes an epoch) and then left a server down keeps the old primary held until that server answers or an operator takes the epoch. The answer's timeline is the highest of the received timeline (else that of the last checkpoint) and `min_recovery_end_timeline`, which a promotion writes before its next checkpoint.

  **The held server of the map group asks again by itself.** The claim that follows the end of a hold can be voided (the owner of the newer epoch still renewed a lease, for example one a given-up bootstrap had not let go of), and then no marker is left to ask about. The leader's repair leaves the map group alone, and with that group down there may be no leader. So while its primary of the map group waits because of the epochs and no hand-over marker is left, the server asks again with growing waits (10 seconds up to 2 minutes), on the same proof as before and always with an answer from every server: no bootstrap active, no standby promoted, and the rules above for the claim. The hold is still ended before the claim, because a claim is granted only by a renewal round and no round runs for a group whose hand-over marker is there. A give-up runs to its end (at most 2 minutes) whether or not its caller still waits.\n\n  **A proof covers one epoch.** Whoever is about to ask the servers what they did with a group (the held server itself, the repair of the leader, the rollback of a switchover or failover, the path with a server declared lost) first reads the highest epoch and its owner from a majority. The request carries both (`provenEpoch`, `provenOwner`), and the server claims above exactly that epoch: when another was taken since, or the request names none, nothing is claimed, the hold stays and the call is repeated. A caller of an older build sends neither, and no list of standbys either, so it ends a hold only where no newer epoch exists, which is every case before all servers run 0.6.0.
- **No proof** (the candidate does not answer or is no standby): the group waits, and the operator may take the epoch and accept the loss. Never a timeout.

Two known limits, both ended by `kingresd -take-epoch`: a promotion that is repeated by the same server takes a new epoch every time, so one server that is silent keeps the old primary held after a repeated failover (reusing the epoch is not done); and a claim of the old primary that reached only its own grantor and was then dropped leaves a record that names the old primary itself, which neither the leader nor the server asks about.

The repair leaves alone only the groups of an unfinished failover, not every group: a failover of another group can wait for an operator for hours, and an automatic one is started again after a cancel for as long as its server does not answer. An unfinished failover with the map group, an unfinished restore of the preferred primaries, and a task whose groups cannot be read count for every group. A restore of the cluster, or of an instance, holds its groups with the same hold rules; the repair sees it by the marker that the restore puts on every server before the hold and takes away after the release.

A failover that pauses because it could lose data keeps the fence lease, so an old primary that came back cannot start until the operator cancels the task or accepts the loss; the alert and the pause reason name both, cancelling first. Follow-up after 0.6.0, not done: such a paused automatic failover could end by itself when the old primary is back and provably has everything.

## Activation

The rule of a group is on once its epoch is above 0 on a majority. A running primary that holds its lease takes the first epoch above everything a majority has recorded when the group has a standby and **every member has said that it keeps epochs**; never while a failover or a hand-over of the group is under way, and never for a group whose primary is down. An upgrade that stops half way therefore changes nothing.

- A server that is away during the activation keeps epoch 0 in its directory and is refused when it returns: the activation is on a majority.
- A stale directory left by a failover under 0.5.x is refused the same way, once the current primary has taken its epoch.
- Before the activation the protection is that of 0.5.6. Nothing protects a failover that happened under 0.5.x against a return before the activation.
- A promotion before the activation (a rolling upgrade) takes no epoch and works as before.
- A server of 0.5.x cannot be added once a group has a record.

**No downgrade of a single server after the activation.** A 0.5.x server sends no epoch, so grantors that have one refuse it and it gets no lease. That is also what keeps a returning 0.5.x server from starting.

**An image rollback of the whole cluster** to 0.5.6 works: 0.5.6 ignores the new fields, and drops them when it rewrites a file. A failover under 0.5.6 can leave the directory that was left behind with the higher epoch, so after the next upgrade the old records of a grantor do not count: a grantor that finds its `grants.json` rewritten without epochs (the marker says it had them) keeps of each group only the server that file names as its holder, with no epoch, and says in its answers that its epochs are void. A primary that is refused takes the epoch out of its own role file only when **a majority of the members** answers that and names this server as the last holder. A server's own file is no proof: a server that was down during a failover under 0.5.6 still names itself. This also covers a current primary whose own file was never rewritten and which the others refuse. Without that majority the server is held and says why (`primaryHeldBack`). From a voided grantor a directory without an epoch gets a lease only if its server is that last holder, so an old primary that is started before the last primary waits for it or for the operator. The running primaries take a new epoch by the activation.

Two cases stay. 0.5.6 rewrites a grants file only when a grant changes, so a server on which none changed is not detected; its records and directories are still those from before the rollback, and it alone is no majority. A rollback without any failover may leave every file as it was: the epochs then simply stay. If 0.5.6 dropped the epoch of a role file (it does so only when it writes the role) while the grantors keep it, the primary is held until the operator takes the epoch.

## Backup, restore and copies

The epoch is in the role file (beside the data directory, not in it) and in kingresd's lease directory. A restore of the database changes neither, whatever it does to the catalog term.

| Case | Rule |
|---|---|
| Restore in place of a cluster or a table to an earlier time | The role file keeps its epoch: a write of a primary's role never lowers it |
| A restore that has to make the primary's directory again | It claims the group: the restore is the operator's decision |
| A data directory or volume copied to another server | The equal epoch belongs to another owner: refused |
| A volume or lease directory rolled back by a snapshot | Its epoch is older than the majority's: refused |
| A clone into a new cluster | New records; the first request records the epoch it carries |
| Rebuild of an old primary into a standby | Proved by the epoch: the grantor of the server has recorded one above the directory's (the catalog term counts only while neither has an epoch) |

## Readers of the lease files

`grants.json` is read by the grantor alone; it gains `epochs`, `members`, `blank`, `epochFormat` and `rolledBack`, which 0.5.x ignores. The claim marker (`claimepoch.<group>`) is read by the lease manager alone. The fence marker is read by the watchdog; `enforced.json`, `topology.json` and the markers by the lease manager and the start of `kingresd`; `lease.json` of an instance by its watchdog. No bucket, credential or ledger code reads any of them.

## Groups without standbys and single servers

They are never activated, their epoch stays 0 and they behave as before. A group that lost its last standby after it was activated keeps its epoch: its primary then waits at a start for its lease, which in a cluster of several servers needs a majority. That is one new way to stay down, accepted here because the directory may be the superseded one.

## What an operator sees

Per shard group, `ShardGroup.lease` says whether a returning old primary is refused (`oldPrimaryRefused`) and, while it is not, which servers the activation waits for (`oldPrimaryWaitsFor`); `kingresd` also warns about them.

## Consequences

- A rolling upgrade keeps working: 0.5.x grantors ignore the new fields.
- A server that joined, or lost its grant file, does not count for a group until it has heard the holder or the records of the others. With another server down the group can wait for that.
- A held primary is named by the alert `primaryHeldBack` (server, group, reason); none can be stored while the map group's primary is the held one.
- Separately from the epochs, a directory with the mark of an unfinished copy, or a standby without `standby.signal` or `recovery.signal`, is never started.
- Known limit: when the candidate had taken an epoch, ending the mark of the hand-over needs an answer of every member (a majority is enough when it had taken none), so one silent member, even one without an instance of the group, keeps a held old primary held until it returns or is removed.
- Known limit: a promote call that passed its check of the stopped primary, stalled for longer than the grace of the repair and outlived its cancelled request could take the epoch after the old primary had run again and died, and promote a standby without the last writes of that run. The epoch keeps two primaries apart in this case too; it does not make the standby complete.

## Alternatives considered

- **A confirmation before the lease is asked for** (claims, cached catalogs and member lists of the other servers, declarations of lost servers). Built and reviewed twice. It failed three ways: a declaration left over from an earlier hold, an adoption that skipped the check, and a catalog term that a restore lowers. Each needed its own patch, and the check was not atomic with the grant.
- **Trusting a majority of grants alone:** the fault of issue 120.
- **The catalog term as the order, checked by the grantor:** one number for all groups, lowered by a restore, and the grantor's copy of the catalog can be long behind.
