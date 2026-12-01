<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0045: Every server of a cluster has the same set of optional packages, and a difference is reported by `kingresd`

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 16: build options of the released packages and extension packages", decision D2 (the consequence for clusters); accepted as proposed by the project owner on 2026-11-30

## Context

A language created in a database exists on every node of its placement, and a standby can be promoted (extension-management-phase15.md, "Placement").
A server that lacks the module of a language cannot call functions written in it. `kingres_shard` already refuses `CREATE EXTENSION` and `add_node` with
KE004 when files are missing, and `check_cluster()` has the `extension_*` findings, but `check_cluster()` lives in `kingres_shard`, which one line of
work changes at a time.

## Decision

1. `kingresd` reports the optional packages and the build options of every server (from files the packages install), and compares them across a cluster.
2. The alert `packageSetDiffers` is a warning when the sets or versions differ, critical when an installed extension needs a package that a server
   lacks, and informational when only the JIT package differs (JIT does not change results).
3. No SQL object is added by this phase: the existing KE004 and `check_cluster` kinds cover what SQL can see.
4. Phase 19's upgrade run is not finished while `packageSetDiffers` is raised.

## Consequences

- The check works in the control plane only and needs no change of `kingres_shard`.
- A cluster that mixes packages during a rolling upgrade shows the alert until the last server is done, which is the intended signal.
- An operator who removes an optional package from a server that a database uses gets a critical alert and not a silent failure at the first call.

## Alternatives considered

- **A new `check_cluster` finding in `kingres_shard`:** it cannot see packages without a new probe, and the extension is owned by another line of work;
  the control plane can see the files directly.
- **Refuse any mixed set at `add_node`:** the existing KE004 path does this for extensions that need the package; refusing every difference would block a
  server that has JIT only on some machines for no result difference.

## Notes

- 2026-11-30: accepted by the project owner as proposed. The levels are as in the decision (warning, critical, information for JIT only); the upgrade run of phase 19 stays open while the alert is raised, and a mixed set at `add_node` is not refused beyond what the existing KE004 path already refuses. The owner did not choose the stricter option.
