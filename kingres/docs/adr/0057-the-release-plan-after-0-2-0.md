<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0057: The release plan after 0.2.0

- Status: Accepted; its plan after 0.3.0 (decisions 3 and 4) is superseded by [ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md) (2026-11-30)
- Date: 2026-11-30
- Source in architecture.md: "Phase 16", "Phase 18", "Phase 19", "Phase 20", "Phases 21 to 24" and "Phase 17"; decided by the project owner on 2026-11-30 through the answers D6 (phase 16), L2 (phase 18), K-b and K-a (phase 21), C-f (phase 23), T-f (phase 24), the note on P17-T1 (phase 17) and the correction that phase 22 is the first item of the release after 0.3.0

## Context

Release 0.2.0 is prepared and dated 2026-12-02 in the repository (`kingres/CHANGELOG.md`, `docs/dev/releases.md`). Several phases have been designed and are waiting for a release to carry them, and the owner has now answered the open questions that decide where each one goes. Before this decision the documents said only that phases 19 and 20 are assigned to 0.3.0 (the schedule of phase 19 and decision M6 of phase 20) and left the others without a release: phase 16 had the recommendation "after phase 15", phase 18 task 1 had the recommendation "the next release", and phases 21 to 24 were "planned, none scheduled".

The facts that shape the plan, read in the documents of the phases:

- Phase 18 task 1 (the server's own check of the anchors and the scheduled audit of the publication) is built and reviewed on the branch `p18-anchors` by another team and is not merged. It is small, and until it ships the documents have to say that the check is missing.
- Phase 19 (upgrade of a cluster from the console) is built by another team in parallel. Its helper must install a set of packages in one transaction ([ADR 0046](0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md)), because phase 16 splits the product into a main package and optional packages. Phase 21 (Kubernetes) needs phase 19 to support container clusters.
- Phase 16 changes the packages of every platform (five packages for each of five platforms and two images for each major) and adds search-and-bind LDAP to the first release. Phase 20 includes the move of a WAL, which the owner decided ships without a condition (M10).
- Phase 22 (backup and restore) is to come before phase 23 (clone and snapshot, which the owner placed in the release after 0.3.0) and phase 24 (live transfer): the owner decided that phase 24 comes after phase 22, that both directions of it (in and out) are offered together, and that its outgoing direction is built push first, pull later.
- Phase 17 (benchmarking, chaos testing and performance) measures the product as it is. The owner decided that it comes last, after every phase up to 24 is done and the main release is out, and that its regressions are findings the owner decides on.

## Decision

1. **Release 0.2.1 carries phase 18 task 1.** Release 0.2.0 is tagged as prepared; a small release soon after carries only that task, with the changelog and the documents corrected in the same release. This record decides the release and nothing else about the content of 0.2.1: what else, if anything, goes into it is not decided here.
2. **Release 0.3.0 carries phases 16, 19, 20 and 21**, all of each, as decided for each of them (phase 16: D6; phase 19 and phase 20: their earlier decisions; phase 21: K-b, with the Helm chart and the operator together, K-a). Inside the release the order of dependence holds: the helper of phase 19 takes a set before phase 16 builds its packages, and phase 21 builds on what phase 19 gives to container clusters.
3. **After 0.3.0 the order is: phase 22 first, as the first item of the next release (0.4.0 unless the owner names it otherwise); then phase 23, in the release after 0.3.0 (C-f; database clone and snapshots first, table snapshots in the same release if finished, otherwise in the one after); then phase 24, after phase 22, with both directions together (T-f).** The release numbers of 23 and 24 are not fixed by this record beyond that; their order is.
4. **Phase 17 comes last**: after every phase up to 24 is done and the main release is out. Its regressions are findings that the owner decides on, each one; nothing in it is fixed without that decision. The laptop is used to build its tooling and run its correctness chaos within the disk budget the owner set; published figures come from rented dedicated machines within the owner's spend ceiling.
5. A phase that turns out to be late does not move into another release by itself. Moving a phase to a later release, or splitting a release, is a decision of the owner and is recorded as a new ADR.

## Consequences

- **0.3.0 is large.** It holds four large phases, two of which (19 and 21) are built or to be built in parallel by other teams, and the move of a WAL in phase 20, a failing fault test of which holds back the release (M10). The date of 0.3.0 depends on the slowest of the four, and a delay in any one of them delays all. The owner chose this knowing that the alternative was smaller releases (for phase 16, its own release after 0.3.0).
- **One upgrade for customers**, instead of several: the packages with the optional packages, the console upgrade that can install them, the warm-up of tables and Kubernetes arrive together. The cost is one larger test and review effort at the end, and a longer wait for each of them.
- **A coupling inside 0.3.0**: phase 16 cannot ship its packages unless phase 19's helper installs a set, and phase 21's container clusters cannot be supported unless phase 19 supports them. If phase 19 is late, phases 16 and 21 are late with it, by the ADR 0046 ordering rule and by the dependence of phase 21.
- **0.2.1 is an extra release**, with its own gates, in which the gap of the anchors check is documented until it ships; the check of the server's own anchors is not the independent check, and the documents keep saying so.
- **Phase 22 is the first item of the release after 0.3.0**, which keeps 0.3.0 from growing further and puts backup, which operators ask for, at the head of the next release. Phases 23 and 24 wait for it; a customer who needs a clone or a live transfer waits for those releases.
- **Phase 17 measures last**: nothing in 0.3.0 or in the releases of phases 22 to 24 is held for performance figures, and a regression it finds is fixed in a later release, by the owner's decision. Phase 20's measurements (its task 21) stay its own and do not wait for phase 17.
- The schedule statements in the architecture, the README status table, the work log and the phase designs follow this record; the phases' own sections keep their detail.

## Alternatives considered

- **Phase 16 in its own release after 0.3.0 (the recommendation).** A smaller 0.3.0 and a package change that is easier to review and to roll out; rejected by the owner for one upgrade and one date.
- **Phase 18 task 1 in 0.2.0 or in 0.3.0.** In 0.2.0 it would change the release commit and repeat its release checks and delay 0.2.0; in 0.3.0 it would be the longest wait for a closed gap. 0.2.1 was chosen.
- **Phase 21 in its own release, or the chart before the operator.** The owner chose both together in 0.3.0 (K-b and K-a).
- **Phase 24 one direction at a time, or pull first.** The owner decided both directions together after phase 22 (T-f), and corrected the outgoing direction to push first, pull not offered until push exists (T-i).
- **Phase 17 early, to guide the others.** The owner decided it comes last, so that it measures the finished product; the cost is that nothing it finds can shape the designs of phases 16 to 24.
