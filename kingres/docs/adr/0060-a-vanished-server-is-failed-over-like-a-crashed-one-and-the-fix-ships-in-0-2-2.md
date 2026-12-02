<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0060: A vanished server is failed over like a crashed one, and the fix ships in a patch release 0.2.2

- Status: Accepted (decided by the project owner on 2026-12-02)
- Date: 2026-12-02
- Source: [../design/ha-phase5-part2.md](../design/ha-phase5-part2.md) (the failover steps, the promise of about 15 to 30 s after the decision, and the rule that an unreachable old server is treated as dead), the run of the phase 21 chart on kind on 2026-12-02 and the investigation that followed it.

## Context

Automatic failover is promised to make a group writable again about 15 to 30 s after its decision, and the decision comes about 30 s after the primary's server falls silent. A server that crashes keeps that promise: its addresses answer with a refusal at once, and in the cluster tests writes work again about 52 s after the kill.

A server that vanishes does not. When a host loses power, a switch port goes down, a cloud node disappears or a pod address stops answering, packets to it are dropped and nothing answers. The investigation measured this on 2026-12-02 with a cluster test that makes every address of the lost server drop its connections (no root needed), on PostgreSQL 18 and 19, with the code of release 0.2.1:

- The decision came on time, about 34 s after the loss.
- The failover task started only about 14 minutes later, and after 20 minutes the group still had no primary. The old primary is fenced by its lease within about 10 s, so no data was at risk; the group was unavailable.

Two causes were found:

1. **No connect timeout.** The client that the failover uses to call other servers has no bound on connecting, so each call to the lost server waits for the operating system's own limit (about 134 s), and a call that may be repeated is tried three times. The checks before the failover and its first steps call the lost server several times, although the design says an unreachable old server is to be treated as dead.
2. **The data-loss verdict ages from the wrong clock.** With the first cause removed, the step "Choose the standby" stopped with "could lose data (possible)" and waited for an operator. The verdict asks whether the group streamed a synchronous standby at its last check, and it judged the age of that check from the time the check row was written. That row is written every few seconds behind the heartbeat, so for a server that vanished between two rows the corrected age could pass the limit of 30 s even though the leader had heard from the primary moments before. A crash hides this most of the time; a vanished server meets it.

## Decision

1. **A vanished server is failed over like a crashed one.** The client that calls other servers has a connect timeout (5 s by default), a connect that timed out is not repeated against a server that the failover already counts as lost, and the failover does not wait for a lost server where the design says it need not: the checks before the start and the steps that freeze and stop the old primary treat a server that the majority found silent as unreachable at once. The lease fence still decides when the old primary is gone; only the waiting is removed.
2. **The data-loss verdict ages from the last heartbeat (the owner's choice of 2026-12-02).** The age that "Choose the standby" compares with its limit is the time since the leader last heard from the old primary, not the time since the last check row was written. The guard is as strict as before: a group that did not stream a synchronous standby at that last contact is still "possible" data loss and still waits for an operator. Every row of the verdict table is tested.
3. **The fix ships in a patch release 0.2.2 (the owner's choice of 2026-12-02).** It is made from maintenance branches `kingres-18-0.2` and `kingres-19-0.2`, cut from the tags `kingres-0.2.1-pg18` and `kingres-0.2.1-pg19`, as `kingres-18-0.1` and `kingres-19-0.1` were cut for 0.1.1. The release carries this fix and the fixes already on the main branches that matter to a running 0.2.1 cluster (the settings of a server that two writers changed at once, a port clash seen in the log directory, the job count of the image build reaching the bundled extensions), the base image of the container build pinned to a snapshot in which its packages agree, and the version number; nothing of 0.3.0. Its release check runs again what these changes touch, on both majors.

## Consequences

- A group whose primary's host vanishes is writable again in about the time of a crash (the release check measures it), without an operator, unless its standby was not synchronous at the last contact, which is the case the guard exists for.
- Until 0.2.2 is out, the limitations page and the release notes of 0.2.1 name the issue and the way out: an operator can start the failover by hand once the decision is shown, and the failover goes on when the lost host comes back.
- The next release of the main line (0.3.0) carries the same fix.
- Two branches more to keep for as long as 0.2.x is supported.

## Alternatives considered

- **Write the check row more often** (for example every 3 s). Simpler, but more writes to the system database, and the timing edge stays in principle. Not chosen.
- **Leave the verdict and document it.** Automatic failover would wait for an operator whenever a host vanishes, which defeats it. Not chosen.
- **Ship the fix only with 0.3.0.** 0.2.1 users would keep the issue until then. Not chosen.
