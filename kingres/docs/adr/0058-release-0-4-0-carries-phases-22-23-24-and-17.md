<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0058: Release 0.4.0 carries phases 22, 23, 24 and 17

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 17", "Phases 21 to 24", "Phase 22", "Phase 23" and "Phase 24"; decided by the project owner on 2026-11-30 after [ADR 0057](0057-the-release-plan-after-0-2-0.md); replaces the plan of ADR 0057 for the time after 0.3.0

## Context

[ADR 0057](0057-the-release-plan-after-0-2-0.md) fixed 0.2.1 and 0.3.0 and left the time after 0.3.0 open: phase 22 was the first item of the next release (0.4.0 unless the owner named another number), phase 23 was in the release after 0.3.0, phase 24 followed phase 22 with no release number, and phase 17 came last of all phases with no fixed release.

The owner then decided, in these words (translated from Persian): "Let us have phases 22, then 23 and 24, in version 0.4.0, and phase 17 in version 0.4.0, run when all the phases are finished."

The earlier note of the owner on phase 17 (decision T1, [ADR 0056](0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md)) was: after all phases are finished and the main version is released, at the end of all phases, in the last version. This decision makes it concrete.

## Decision

The plan after release 0.2.0, in full:

1. **Release 0.2.1 carries phase 18 task 1** (unchanged, ADR 0057).
2. **Release 0.3.0 carries phases 16, 19, 20 and 21** (unchanged, ADR 0057).
3. **Release 0.4.0 carries phases 22, 23, 24 and 17**, in this order:
   - phase 22 (backup and restore) first;
   - then phase 23 (clone and snapshot) and phase 24 (live transfer), phase 24 after phase 22 with both directions, in and out, together (T-f; the outgoing direction is built push first, T-i);
   - phase 17 (benchmarks and chaos) last, run when phases 22, 23 and 24 and every earlier phase planned for a release are finished, before 0.4.0 is released.
4. **0.4.0 is released after phase 17 is done.** The last version is 0.4.0 and phase 17 runs at its end. "The main version is released", in the owner's earlier note, is read as: every other phase of 0.4.0 is finished.
5. **Phase 17's own decisions stand** ([ADR 0056](0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md)): the laptop builds the tooling and runs the correctness chaos under a 4 GiB budget; published figures come from rented dedicated machines within the spend ceiling; a regression is a finding the owner decides on.
6. **Phase 8 has no fixed release, by the owner's decision of 2026-11-30**: it ships in the next release that follows the moment all its increments are finished, each having passed its harness on both majors and its independent review as its design requires; it is not tied to 0.3.0 or 0.4.0 and does not hold either back. Its work is on branches of another line of work and nothing of it is merged.
7. As in ADR 0057, a phase that turns out to be late does not move into another release by itself; moving a phase or splitting 0.4.0 is a decision of the owner and a new ADR.

## Consequences

- **0.4.0 is a large release.** It holds backup and restore, clone and snapshot, live transfer, and the benchmark campaign and chaos soak. Its date depends on the slowest of them, and on phase 17's campaign, whose machine time is estimated in its design and in ADR 0056. A delay in any phase delays the release.
- **A regression found by phase 17 is a finding the owner decides on** (R1). It holds 0.4.0 only if the owner says so; nothing is fixed or waived without that decision.
- **Phase 17's figures are of 0.4.0's code**, the code of phases 22, 23 and 24 included; they are made after those phases are finished and not on 0.3.0.
- The designs of phases 22 to 24 can no longer be shaped by what phase 17 finds, as in ADR 0057; the benefit is that the figures describe the product that is released.
- The schedule statements in the architecture, the README status table, the work log and the designs follow this record. The sentences in ADRs 0052, 0054, 0055 and 0056 that named the release differently carry a dated note that points here.

## Alternatives considered

- **Separate releases for phases 22, 23 and 24 (the recommendation of their designs).** Smaller releases, backup earlier for operators; rejected by the owner for one release and one upgrade.
- **Phase 17 after 0.4.0, in a release of its own or with no release.** The release would not wait for the campaign and its figures would be of a released product; rejected by the owner, who wants the figures taken before 0.4.0 goes out.

Note of 2026-11-30 (a point of this record that is not settled): the owner's words ("phase 17 in version 0.4.0, run when all the phases are finished") do not say whether 0.4.0 is tagged before or after phase 17 runs. Point 4 of the Decision ("0.4.0 is released after phase 17 is done") and the sentence of the Alternatives that the owner "wants the figures taken before 0.4.0 goes out" are the reading of the record, not words of the owner. The design of phase 17 works either way (its section 19.1) and the choice is put to the owner (question `R-P17-2`): whether 0.4.0 waits for the campaign and the soak on the release candidate, with a fix after a finding re-running what it touches, or is tagged first and phase 17 runs on the tagged code with its fixes going to the next release. Until the owner answers, no statement of a release date or of a published figure depends on it. The other decisions of this record are not changed.

Note of 2026-11-30 (second round of the owner's answers): the point left open above is decided (question R-P17-2, the option "0.4.0 waits, with a limit you control"). **0.4.0 is tagged after the benchmark campaign and the chaos soak finish on its release candidate.** A fix after a finding re-runs only what it touches before the tag. The owner sets a **time limit** for the wait when the campaign is planned (a date or a number of rig-days from its start; the value is not set yet), and may at any time say to release and carry the rest to 0.4.1; 0.4.0 is then tagged with what is finished, its release notes and the guide state which parts of phase 17 are not done, and the claims that need the full criterion are not made. Point 4 of the Decision therefore stands as written, with that limit.

Note of 2026-11-30 (second round, conditions for what ships when a gate fails; the owner's answers `R-P24-3`, `R-P21-4` and `R-INT-2`, recorded in [the integration plan](../design/releases-0.3-0.4-integration.md)). These are the owner's conditions and none of them splits a release by itself: (1) **if a gating trial of the incoming live-transfer direction (V4 or the throughput spike S1) does not pass, the outgoing direction ships alone in 0.4.0** and the incoming direction follows when its gate passes; 0.4.0 is not held for it, and point 7 of the Decision (a new ADR for moving a phase) is not needed for this case. (2) **If phase 19 has not accepted the container requirements of phase 21 for 0.3.0, the operator ships without upgrades** and 0.3.0 is not held; the manual procedure of the chart is the one path to upgrade a container cluster. (3) **0.3.0 ships the console upgrade of phase 19 with the backup confirmed by the administrator** in the start request, because the managed backup of phase 22 exists only from 0.4.0; the console says plainly that the restore point of the run's third step is a WAL marker and not a backup. The extension versions and the other numbers of the two releases are allocated in the integration plan, in merge order.

Note of 2026-12-06: point 6 is changed by the owner's decision of 2026-12-06, [ADR 0074](0074-release-0-4-0-also-carries-phase-8-after-phase-23.md): **0.4.0 also carries phase 8, after phase 23** (22, then 23, then 8; 24 as above; 17 last, its figures including phase 8). The other points of this record are not changed.
