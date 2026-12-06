<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR XXXX (number to be given at merge): The lease watchdog is started with the primary that a restart brings back

- Status: Accepted (a defect of 0.3.0, fixed in 0.3.1)
- Date: 2026-12-06
- Source: a finding of a test agent on 0.3.0; ADR 0060 and the lease design (the watchdog, F2-13); the work log of 2026-12-06

## Context

The lease watchdog (`kingres-watchdog`) of a primary exits when its instance is not running ("nothing left to watch") and is started only by `kingresd`, from the lease manager: after a renewal round that left a valid lease of an enforced group (`afterAcquired`), after the start the manager makes itself, and when a promoted instance is attached. After a planned restart of a primary (`config.restart`, the restart of an instance, a stop and a start) the watchdog was therefore started again only by the next round, up to one renewal period (2 s by default) after the instance was back, and a round that ran while the instance was down started a watchdog that ended at once. A switchover or failover precondition (`No watchdog runs for the primary ...`, 409 `cluster_inconsistent`, F2-13) asked in that gap was refused.

## Decision

1. The instance manager has a hook, `SetStartedHook`, called after every start it made that passed the start gate (not for an instance found running, not for a refused start). `kingresd` installs one that, for a primary instance with a known group, calls `lease.Manager.InstanceStarted(group)`.
2. `InstanceStarted` acts only when this server holds a valid lease of the group (with the safety margin), the group is enforced, and neither the fence marker nor the hand-over marker is on disk. It writes the watchdog file with the **rest of the held lease** (never a fresh full one) and starts the watchdog (`ensure`, idempotent: a watchdog that still runs is left alone) **only if that write succeeded** (`writeWatchdogFile` says so; a watchdog started beside a stale file would count a fresh validity from "seq changed" and outlive the lease). The rounds (`afterAcquired`) and `Attach` follow the same rule.
4. The hook (`watchdogAfterStart` in `cmd/kingresd/ha_leases.go`) acts only for a primary with a known group, and when no watchdog runs right after its call (the old one ends, still holds its lock for up to one poll of 250 ms, and a new one started meanwhile ends at once) it asks again every 100 ms for 3 s until one runs. Each ask checks the lease again. If even that fails, the next lease round starts the watchdog as before, so the gap is bounded by a round in that rare case.
5. The watchdog is stopped as before: it ends by itself when its instance is not running, and it stands down on an orderly stop of the service. Nothing kills it.

## Orderings and why fencing is not weakened

- **Lease lost while the restart runs.** The start gate refuses the start (fence marker, wait marker, relinquished marker); the hook runs after the gate only. If the lease runs out between the gate and the hook, `InstanceStarted` sees it is not held and starts nothing; the lease manager's check fences the instance as for any primary, and the next round that wins the lease starts the watchdog (`afterAcquired`). A watchdog started a moment before the loss reads a file that carries only the rest of the lease, so it fences at the same time the old one would have.
- **Restart during a failover.** The failover relinquishes the lease first (marker), so the hook starts nothing for the old primary; a restart of the promoted instance starts its watchdog only after `Attach` made the lease guard it.
- **Standby promoted, old primary turned into a standby.** A standby is not a primary for `GateInfo`: no hook call. `DisarmWatchdog` and the "off" file are unchanged.
- **Crash against planned restart.** After a crash nobody calls `Start` through the manager but the lease manager (`startPrimary`) or the operator; both reach the hook, so the watchdog follows a crash recovery too. A crash of `kingresd` itself is the case the watchdog exists for; it is untouched (detached process, own session).
- **A restart while the old watchdog is ending.** The retry above closes the gap in all but a pathological case.
- **A watchdog that survives the restart.** If the instance was back before the watchdog polled (250 ms), the old watchdog never ended; `ensure` finds its lock held (or its process alive) and starts nothing, and the new file only refreshes its deadline to the rest of the lease.
- **Group not enforced (no standby).** Nothing starts here, as before: the idle file rule (FO-01) is unchanged.
- **The hook runs under the lock of the instance.** It starts a process and writes a file; it never starts, stops or restarts an instance.

## Consequences

- A switchover or failover asked right after a planned restart finds the watchdog running (cluster tests `TestSwitchoverRightAfterAPlainRestartOfThePrimary`, `TestSwitchoverRightAfterConfigRestartOfThePrimary`), and the restarted primary is still fenced after a lease loss (`TestWatchdogAfterARestartStillFencesALostLease`).
- No change to the REST contract, the migrations or the watchdog program.
