<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0079: The recheck of a live transfer compares the primaries and the facts that do not move on their own, and says which fact made it stale

- Status: Accepted (decided on the recommendation of the implementer, as the owner allowed for 0.4.0)
- Date: 2026-12-09
- Source: design `live-transfer-phase24.md` S4 and N10; ADR 0077 (the redrive of a paused prepare); the cluster test `TestLiveSecretsAPausedTransferGoesOnWhenTheKeyIsBack`.

## Context

After the key of a paused transfer came back, the redrive of ADR 0077 submitted `transfer.out.prepare` again, and its first step (`prepare.recheck`, "Check that the report is current") ended the transfer as `failed` with `preflight_stale`, so the test never saw `streaming`. The answer said only that "the facts changed"; four different checks lead to it (the digest of the report, a blocker of the report, the structure of a table, the instances of a group), and the log said nothing about which one.

With the reason logged, the cluster run showed `instances of group: 0, 1, 2`: the baseline of a transfer keeps, for every group, the primary and **every running standby** (the endpoints that the subscriptions list), and the recheck compared the whole list. The test restarts all three servers; at the moment of the recheck the standbys were not running yet, so the list of every group was shorter. Nothing that the transfer is made of had changed: the prepare reads the instances of the moment, and a subscription that lists a standby that is down for a while, or lacks one that is not up yet, still finds the primary.

The first suspect, the free space of the WAL volume in the digest, is a fault in waiting and not the cause of this run: `GroupFacts.WALFreeBytes` and `WALDeviceBytes` are in the digest, but the feed does not read them yet (the report says `wal_headroom_not_measured`), so they are 0 in every report. They would become the same kind of fault the day the feed measures them.

## Decision

1. **The recheck of the prepare compares the primary of each group, not its standbys.** The baseline gets `primaries` (group to `host:port`, from the first endpoint of the group); `prepare.recheck` ends the transfer as stale when the primary of a group is another one, or a group appeared or went. A baseline without `primaries` (a record made by an earlier build) is compared as before, instance by instance. The readers of the keeper that watch a running transfer keep the full comparison: a standby that is added or lost after the start is still shown to the person.
2. **The digest leaves out the free space and the size of the WAL volume** (`WALFreeBytes`, `WALDeviceBytes`), like the slots in use (N10): they move with every write, every restart and every resize, and they decide only the blocker `wal_headroom`. The recheck builds the report again from the bytes of its moment and refuses a report that cannot start (`blocked: wal_headroom`). That rule holds once the space is measured; **0.4.0 does not measure it** (the feed leaves both fields 0, the report says `wal_headroom_not_measured`, the guide and `limitations.md` say so), so in 0.4.0 the guards are the per-slot cap and the alert `slotHeadroomLow`. A unit test shows the rule with fed input. The wal_level, the slot and sender limits, the leaves, the target and the settings stay in the digest.
3. **The refusal says which fact made the report stale**, in codes and names of this cluster only: `report` (the digest differs), `blocked: <ids of the open blockers and unacknowledged items>`, `structure: <tables>`, `instances of group: <group ids>`, `no_baseline`. The text is in the message of the task step and in one log line of kingresd; the state detail of the transfer stays `preflight_stale`. Never a text of another server.

4. **The baseline then records what the prepare really used.** The prepare takes the instances of its own moment, so the subscriptions list only the standbys that are running then. Just before the subscription of a group is made, the run stores the endpoints it is made with in `baseline.endpoints` of that group (`OutRun.OnSubscribed`); the primaries and the structure stay those of the start. The hint `liveTransferConnectionHint` compares the instances of now with these, so a standby that was down at the prepare and comes back raises the hint (a later failover to it would find a subscription that does not list it). A test shows it: started with standbys A and B, prepared with only A, B returns, the hint is raised. If making the subscription then fails, the group keeps the endpoints of that attempt until the redrive records those of its own moment; nothing reads them meanwhile, because the hint is only computed for a streaming transfer.

## Consequences

- A transfer that waited for its key while the servers were restarted goes on when the standbys are not up yet. A failover of a group while it waited still ends it (the primary moved).
- No REST shape changes: the stored baseline gains an optional member, the problem code and the state detail are the same, the message is longer. `kingres-cli` is unchanged.

## Alternatives considered

- **Drop the endpoint comparison from the recheck.** Not chosen: a primary that moved between the start and the prepare is a change that the person should see before roles are made on the old servers.
- **Wait at the recheck until the standbys are running.** Not chosen: a standby may stay down for good, and the transfer does not need it.
