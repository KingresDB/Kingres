<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0074: Release 0.4.0 also carries phase 8, after phase 23

- Status: Accepted
- Date: 2026-12-06
- Source in architecture.md: "Scope of the first release, and phase 8"; decided by the project owner on 2026-12-06; changes point 6 of [ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md), as its point 7 requires (moving a phase into a release is a decision of the owner and a new ADR)

## Context

[ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md) point 6 gave phase 8 (atomic visibility of distributed transactions across shard groups, and the multi-node ledger with witnesses and a BFT notary, [design/phase8-atomic-visibility.md](../design/phase8-atomic-visibility.md) and [design/phase8-multinode-ledger.md](../design/phase8-multinode-ledger.md)) no fixed release: it would ship in the first release after all its increments were finished, and it would not hold 0.4.0 back.

At this date the ledger part (witnesses and notary) and most of the control-plane part of atomic visibility (P8-4) are built and reviewed on unmerged branches; the extension part P8-1 to P8-3 (`kingres_shard` SQL and C: the record mode, the reader and the enforce mode) is not built. Its design places it after the merges that change the same files, and phase 23 (clone and snapshot) changes `kingres_shard` too.

Asked whether phase 8 is part of 0.4.0, the owner decided, in these words (translated from Persian): "Then after phase 23, bring phase 8 too into the same version 0.4.0."

## Decision

1. **Release 0.4.0 carries phase 8, whole**: atomic visibility (P8-1 to P8-4) and the multi-node ledger (witnesses and the BFT notary), as the owner's decision of 2026-11-28 requires (both parts in one release).
2. **Order inside 0.4.0:** phase 22, then phase 23, then phase 8; phase 24 as ADR 0058 sets it; phase 17 last, so its figures and its chaos runs include the code of phase 8.
3. **The extension part of phase 8 builds on phase 23:** P8-1 to P8-3 start from phase 23's `kingres_shard` and take the extension version that follows phase 23's at their merge (R-INT-1 of the integration plan: phase 8 gives the numbers up); the ledger part takes the next free `kingres_ledger` version. Migration, contract and ADR numbers are taken at the merge, in merge order.
4. **Phase 8's own gates stand:** every increment merges only when the P8-T harness passes on PG18 and PG19 and its independent review is done (design sections 9 and 13); no PostgreSQL core patch (owner, 2026-11-28).
5. **Atomic visibility is off by default** in 0.4.0 as its design states (modes `off`, `observe`, `enforce`); turning it on stays the operator's choice per database.

## Consequences

- **0.4.0 is later.** Its date now also depends on P8-1 to P8-3 (sizes M, L, M in the design) and on the harness runs of each increment on both majors. No date is stated until phase 17's campaign is planned, as before.
- Phase 17 measures the cost of the atomic visibility modes on the release candidate, not on a later release.
- The upgrade of a cluster (phase 19) already handles a database in a mode above `off` (its question Q19); that path is tested in 0.4.0.
- The statements of ADR 0058 point 6, the architecture, the README status table and the integration plan that said "no fixed release" carry a dated note that points here.

## Alternatives considered

- **Keep ADR 0058 point 6 (no fixed release, likely 0.5.0).** 0.4.0 sooner; rejected by the owner, who wants phase 8 in 0.4.0.
- **Phase 8 before phase 23.** Its extension part would then be rebased under phase 23's changes to the same files; rejected by the owner's order (after phase 23).
