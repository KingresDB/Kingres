<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0049: A memory calculator bounds the shared buffers of a server by a ceiling of its physical memory

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 20: memory warm-up of tables from the console", decision M15; decided by the project owner on 2026-11-29

## Context

Phase 20 lets an administrator enlarge the memory of the instances: the memory advice sets the quota and the share of each instance so that the warm
tables fit, and the profiles (`cache`, `analytic`, `custom`, all offered by M11) give the shared buffers and `work_mem` larger ratios. The phase's inner
limit, the warm budget, bounds how much of an instance's shared buffers warm tables may take; nothing bounded how large the shared buffers of a server
may grow together, or whether the private memory of the connections still fits beside them.

Today the memory quota is in effect per instance: every instance of a server derives its shared buffers from the whole quota, so a server with several
instances has several pools of a quarter of the quota (the design of the phase, K2). Many existing servers therefore already hold more shared buffers than
a limit on the server would allow.

The owner's words, translated: "provide a calculator for this, so that the user cannot take, for example, more than 50 percent of the memory of each server
for these, so that memory does not run short for the other work."

## Decision

1. **One ceiling per server.** The shared buffers of all the instances of a server together may take at most a set share of its **physical memory**: a
   setting per cluster with an override per server, **default 50 percent**, which an administrator may lower freely and **cannot set above 60 percent**.
   Every number is provisional until the measurements of the phase.
2. **One calculator.** One piece of arithmetic computes for a server, from its physical memory and the planned values of every instance on it: **taken**
   (the sum of the shared buffers, what the ceiling bounds), **backends** (a stated worst case of the private memory: the connections times a base and a
   factor of `work_mem`, and the autovacuum workers times their maintenance memory), **reserve** (the operating system and `kingresd`, at least 1 GiB) and
   **left** (what remains for the file cache).
3. **What it refuses.** A change that would raise taken above the ceiling, and a change after which taken + backends + reserve exceed the physical memory
   and that raises that sum; each with its own reason and the table of figures of every server concerned; computed before anything is staged, so a
   refusal changes nothing.
4. **Where it applies.** Every path of the phase that sets memory: the advice and its apply, a profile chosen at the setup, at a join or later, a `custom`
   profile, the staged values of an instance created later, and the selection of warm tables through the advice. The existing local change of a quota
   (`PATCH /this-server/settings`) passes it only when the request carries a profile or touches a server whose memory the phase has divided; a quota
   alone on a plain server is answered as in 0.2.0, so that no existing operation starts to refuse what 0.2.0 accepted while the feature is off.
5. **It never refuses the existing state.** A server already above the ceiling is shown so; nothing about it is changed, no upgrade is blocked, a change
   that lowers its taken memory is always allowed, and only a change that raises it is refused.
6. **The two limits combine.** The ceiling is the outer limit (the pools of a server against its physical memory); the warm budget stays the inner one
   (warm tables against each pool). The profiles' own ratio (at most 40 percent of an instance's share in the shared buffers) and the reserve (10 percent
   by default) are consistent with it: for a server whose memory the advice divided, the ratio already keeps taken at about 36 percent of the memory, and
   the ceiling binds where the quota is still per instance, on `custom` ratios and on later instances.
7. **A what-if tool.** The calculator is also a page of the console, a read-only REST operation and a `kingres-cli` command: the administrator chooses
   tables, a profile or a quota and sees the four figures per server and instance, against the ceiling, before applying anything. It computes from the
   figures already collected and reads no server; fresh figures are an operator's request.

## Consequences

- The `analytic` and `custom` profiles, offered before any measurement (M11), are bounded: a `work_mem` whose worst case does not fit beside the pools
  is refused.
- Many servers of an upgraded cluster are shown "above the ceiling" from the first day; that is information, not a fault, and the guide says why (the
  quota per instance).
- The backends figure is an estimate of a worst case, not a measurement; a server can use more (a statement with many sort nodes, many parallel
  workers) or much less. The factors are settings and are measured by the phase before they are fixed.
- A new instance on a server whose memory was divided gets a share that keeps the server under its ceiling, down to a minimum of 512 MiB; the
  creation of an instance (an operation of availability) is never refused for memory.
- One more set of settings and one more refusal to explain; the page shows the figures with every refusal.

## Alternatives considered

- **No ceiling, only the inner budget.** The budget bounds warm tables inside a pool, not the pools against the memory of the server; the advice and
  the profiles could still take the memory that the connections and the operating system need. Not chosen.
- **A ceiling on the quota instead of on the physical memory.** The quota is in effect per instance today and is itself what the advice changes, so a
  limit on it would bound the wrong number and move with what it should bound. Not chosen.
- **A warning instead of a refusal.** It would show the risk and let it happen; the owner asked that the user cannot take more. Not chosen; a warning is
  kept only for the existing state and for the quota alone on a plain server.

## Note of 2026-11-29: details settled by a check of the design

A check of the design the same day showed four details of the decision to be incomplete as worded; the decision stands, and the design
([design/memory-warmup-phase20.md](../design/memory-warmup-phase20.md), section 13) says the following.

- **Point 4, where it applies.** The condition under which the calculator guards a request or the creation of an instance is one and the same
  everywhere: the server has shares, a staged change, **or a profile in force or staged other than `balanced`**. So a quota alone on a server with
  `cache` is checked and staged whole, and a standby placed on such a server gets a computed share instead of a copy of the whole quota.
- **Point 2, the backends.** The figure is a stated nominal case, not a worst case: a hash node may use `work_mem` times `hash_mem_multiplier`,
  parallel workers and several nodes of a plan multiply it, and logical decoding adds memory per sender.
- **The advice of a server whose memory is not yet divided.** Its first advice divides the memory among the instances and can therefore lower the
  shared buffers of an instance; the advice lists every lowered instance and the apply needs the administrator's acknowledgement. Without that, a server
  above the ceiling could never get an advice that fits.
- **The share of a new instance** keeps the server under its ceiling, within its physical memory with the backends and the reserve, and the sum of the
  shares within the memory less the reserve, down to the minimum of 512 MiB. A revert of a staged change does not pass the calculator.

## Note of 2026-11-30: the physical memory in a container

"The physical memory" of a server in the decision is the memory that `serverinfo.Resources` reports, the one function the calculator reads. Phase 21
makes that function report the smaller of the machine's memory and the memory limit of the container (its change K21-C2), and that change is merged
before the calculator, so that in a container the ceiling is a share of the container's memory and not of the node's. The memory of the operating system
that is left over is then memory inside the container's limit. The design ([design/memory-warmup-phase20.md](../design/memory-warmup-phase20.md),
section 13) says this.
