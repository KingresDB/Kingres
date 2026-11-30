<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0056: Benchmarks are published only from rented dedicated machines, and chaos runs under a hard disk budget on the laptop

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 17: benchmarking, chaos testing and performance", decisions B1 to B6, C-a to C-d, F1, L1, P1, P2, R1 and T1; decided by the project owner on 2026-11-30, with two corrections the owner settled the same day (below)

## Context

Outside critiques said that a sharded product has to show real benchmarks, and that a failover mechanism written for this project has to be proven under
faults and not only by unit tests ([ADR 0021](0021-failover-in-kingresd.md) names that as its main cost). The design of the phase
([design/benchmark-chaos-phase17.md](../design/benchmark-chaos-phase17.md)) puts the questions to the owner: where the published figures come from, what
is compared with what and how, what evidence is required before automatic failover is recommended as on by default, what is published, what a
regression means for a release, and when the phase is done.

Two facts shape the answers. The developer's laptop (WSL2 on a Windows drive that has failed before when it filled up) shares one disk and one CPU
between all servers and has no real network, so its figures cannot be compared between systems or published; but it is where the tooling is built
and where correctness faults that need no special privilege can be injected. And the rented rig costs money by the machine-hour, so the work is cut
to a ceiling.

**The owner's corrections the same day.** The answer to B1 ("developer machine only") is read in this sense: the laptop is used to build the tooling and
to run correctness chaos within a hard disk budget (L1); the published figures come from rented dedicated machines within the ceiling of B6. And
phase 17 comes last, after every phase up to phase 24 is done and the main release is out (the owner's note on T1).

## Decision

**Where the numbers come from (B1, B6, L1, C-b).**

- **Published figures come only from four rented dedicated machines** (three servers and one client, of one class, with dedicated cores and a
  measured disk), within a spend ceiling of **about 1,640 machine-hours**: the first benchmark campaign (about 250 rig-hours) and the chaos soak on
  **one** PostgreSQL major (160 rig-hours). The second major gets the short correctness chaos and the sentinel benchmarks only. A figure from the
  laptop, or from a run in which the client machine was the limit, is never published.
- **The laptop builds the tooling and runs correctness chaos within a hard disk budget of 4 GiB**, which is both the default and the maximum (the owner
  chose 4 GiB, not the 8 GiB the design proposed). Everything a run writes lives in one size-limited file system that it cannot exceed; the run stops at
  85 percent of it; private copies of PostgreSQL only; no change to the network or the clock of the WSL machine; no host-wide fault. To fit, the
  sizes were cut: smaller write-ahead log limits, smaller data caps, and a cluster of three `kingresd` processes with two groups (four instances) in
  place of three groups (six), which is refused by the budget check. Network faults, a slow or failing disk, power loss and clock steps run only on
  the rented rig.
- **Chaos runs use the benchmark rig when it is not benchmarking, one after the other**, never together.

**What is compared and how (B2 to B5, C-a to C-d, F1).**

- **The only benchmark program is `pgbench`, with the project's own scripts and a Go driver** for the failover and chaos workloads (pgbench stops at the
  first lost connection). `fio` and `sysstat` only describe the hardware. Nothing else is licence-checked or added.
- **Citus is measured as a fifth system, after the first campaign**, for the transactional, join and analytic workloads only, and not through the
  bucket-move measurements or the chaos nemeses. Its licence and supported PostgreSQL majors are checked first.
- **Two data sizes** (in memory, and about three times memory) for the main workloads (single-key, order-entry, analytic, bulk load); the other
  workloads at the in-memory size.
- **A feature that shows no gain for its stated use stays and is labelled "not shown to help for this use"** in its README and the guide, and is
  reviewed after each release; removal would be a new decision of the owner.
- **The chaos harness is written in Go next to the cluster tests**: the history recorder, a small checker, a schedule generator, and the project's own
  per-key linearizability check. No Jepsen and no linearizability library.
- **S2 (PostgreSQL with Patroni) is run through the failover workload only**, for its time to recover and its lost writes after a few faults, and not
  through the random schedules or the full nemesis list.
- **The headline failover comparison is matched at the lowest documented settings of each product**, with every setting stated and with the defaults
  printed beside it.
- **The exit criterion for recommending automatic failover as on by default** is, on a soaked major: 30 runs of 4 hours with distinct seeds, at
  least 150 events that reached an automatic failover decision, every fault class at least 20 times in total, zero violations of the five checks and of
  the stale-read check, plus 10 runs beyond the safe fault budget; and, on both majors, the targeted scenarios passed and 100 clean switchover
  repetitions on an unloaded rig. The statement is written with the number of runs, the bound (3 divided by n), the failover count and the date. Because
  B6 pays the soak for one major, the other major's statement carries its lower number and its weaker bound.

**What is published, and who decides (P1, P2).**

- **The owner decides for each campaign whether it is published.** A campaign goes to the owner before anything leaves the project; a finding that shows
  a safety problem is reported to the owner before anything public. What holds whatever the owner decides: a published figure always carries its setup and its
  spread (the honesty rules H1 to H3 and H11 of the design), and **a campaign that is not published is still recorded in the work log** (its id, the rig,
  the commit, the counts of valid and invalid runs, the owner's decision with its date, and the findings that became tasks); its results stay on the
  project's storage until he decides. The design adds one rule for the owner to confirm: the decision is for a whole campaign, never for a selection of
  figures within one.
- **Published tables name Patroni and Citus**, and a **named outside expert whom the owner chooses reviews the baseline configuration** before the first
  publication; no figure of Patroni against KingresDB is published before that review has taken place and its remarks are answered in the repository.

**Regressions (R1).** Before a release a fixed sentinel set is rerun on the rented rig against the previous release, interleaved in one session. A
result worse beyond its measured noise is **a finding, written up with its figures; the owner decides for each release** whether to ship, to fix first,
or to waive it with a reason in the changelog. A regression never blocks a release by itself.

**The schedule (T1, with the owner's note).** **No fixed release.** Phase 17 comes **last of all phases**: it is done after every phase up to phase 24 is
finished and the main release is out, so that the tests run on the finished product. No part of it is built earlier, apart from the thin harness that
phase 20 builds for its own measurements; the measurements of phase 20 (the warm-up, the memory profiles, the WAL directory and the memory calculator)
stay with phase 20 and are made in 0.3.0. The facts of the design are re-checked against the code of the day the build starts.

## Consequences

- **The cost is bounded, and the bound has a gap.** About 1,640 machine-hours is the owner's ceiling. The Citus campaign (about 100 machine-hours, a rough
  estimate) and the targeted scenarios and the switchover repetitions on both majors (about 200 machine-hours) are not inside it; the owner has not
  yet confirmed a ceiling of about 1,940 or said what is cut. The design lists the order of cuts.
- **The automatic failover statement is made for one major with its number of runs.** Whether the default may be switched on for the second major on its
  lower number is not decided here, because the exit criterion asks for the evidence per major and the ceiling pays it for one.
- **The laptop covers fewer scenarios.** With 4 GiB there is no third group on the laptop, and anything that depends on the size of data or on a third
  group is covered only on the rented rig; a laptop pass says nothing about those. The campaign file lists what the laptop did not cover.
- **There is no standing rule to point to if a result is questioned later.** The owner's control over each campaign is complete; what can be pointed to
  is that a published figure carries its setup and spread and that an unpublished campaign is in the work log.
- **The first publication waits for an outside review**, which can cost time and possibly a fee, and the reviewer is the owner's choice.
- **The order-entry workload is less complete than a full TPC-C**, and no result is claimed as a TPC result.
- **The headline comparison shows the mechanism, not what a user on defaults gets**; the second table shows that.
- **Phase 17 gives no promise of dates to the outside critics.** No release is tied to it.
- **Needs verification before the build** (the items of the design's section 21.3 and the open points of 21.1): the tree facts are those of 2026-11-29; that
  the WSL2 kernel allows the size-limited file system and that `clustertest` can place two groups on three servers within 4 GiB; the versions, defaults
  and floors of Patroni, etcd and Citus; the licence and supported majors of Citus; which major is soaked first, and the provider and price of the
  rental.
- ADR 0021 (failover in `kingresd`, no Patroni shipped) and [ADR 0022](0022-the-complete-scan-stays.md) (the complete scan stays) are not changed. The
  phase adds no setting, REST path, task, alert or migration; the harness is a developer tool and is not packaged.

## Alternatives considered

- **Borrowing or buying four machines** (B1). The best repeatability and the cheapest long runs, but a larger one-time cost and someone to look after the
  hardware. Not chosen; the owner chose rented machines for the published figures.
- **The laptop alone**, with small data. No published speed figures and no comparison with Patroni, so the outside critique would stay unanswered. Read
  by the owner as the laptop for tooling and correctness only, which is the decision.
- **A ceiling that also covers the soak on both majors** (about 2,280 machine-hours), or **a ceiling for the first campaign only** (about 1,000). The
  first gives the same evidence for both majors at the highest cost; the second postpones the failover proof. Not chosen.
- **An 8 GiB budget on the laptop, or no chaos on the laptop.** More scenarios on the laptop at more risk to the drive, or no laptop correctness runs at
  all. Not chosen; 4 GiB was.
- **Jepsen, or a Go linearizability library.** A second language and runtime with its own licence for a checker that is small in Go, or a library
  with a licence to check. Not chosen.
- **A separate chaos rig**, or **the same nemeses on S2**, or **no chaos on S2**. Higher cost, a full comparison under random schedules, or no
  comparison of failover at all. Not chosen; the failover workload only.
- **Defaults as the headline** of the failover comparison, or both with equal weight. A product's default can decide the result by itself. Not
  chosen.
- **Publishing everything valid.** A rule to point to, with no choice for the owner. Not chosen; the owner decides each campaign.
- **Naming the products with a review by the project only, or not naming them.** Cheaper and faster, but less credible. Not chosen.
- **A regression that blocks above a stated bound, or never blocks.** A rule that may hold back a security fix, or a regression check that is
  decorative. Not chosen.
- **A fixed release for the harness, the first campaign and the soak** (0.4.0 and 0.5.0). A commitment on cost and on what the release notes say about
  speed and failover. Not chosen; the phase comes last.
- **Removing a feature that shows no gain.** Costs compatibility for anyone who uses it. Not chosen; it is labelled and reviewed.

Note of 2026-11-30 (ADR 0058): the schedule (T1) is made concrete: phase 17 is the last item of release 0.4.0, run when phases 22, 23 and 24 and every earlier phase planned for a release are finished and before 0.4.0 is released, on 0.4.0's code ([ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). The words "no fixed release" above mean that no release was named when this record was made; 0.4.0 is named now. A regression it finds stays a finding the owner decides on (R1). All other decisions of this record stand.

Note of 2026-11-30 (the follow-up decision on B1, and corrections after a focused review): **The reading of B1 is the owner's own decision.** On the page the answer to B1 was "Developer machine only". After the page the maintainer asked the owner a follow-up question and the owner answered it the same day, 2026-11-30. The label of the option the owner chose (translated from Persian) is **"Laptop to build, rented machines for publishable figures (recommended)"**, with the text: "Tooling and correctness chaos on the laptop with the 4 GiB budget; the publishable campaign on four rented machines under the ceiling of B6; all other answers stay. This is how B1 'Developer machine only' is to be read; the owner chose it after being told that WSL laptop figures are not valid for a fair published comparison." The two corrections named in the Context above are this decision and the decision on T1. Four statements of this record are corrected by the review and stand as follows: (1) the laptop runs the product's own cluster of three servers and **six** instances, not two groups and four, because the product forms one group per server; the six instances fit 4 GiB by an itemised sum of about 2.5 GB (59 percent) with a write-ahead log limit of 96 MB and a slot limit of 48 MB per instance; (2) the laptop's run stops at 75 percent of the budget, not 85, watches every half second, and what it can write is bounded by its settings so that the limit of the file system is the last line; crash dumps, temporary files, caches, memory, processes, CPU and total bytes written are bounded or forbidden as well; (3) the figure "about 250 rig-hours" and the ceiling of "about 1,640 machine-hours" were for three repetitions and fewer cells than the decisions require: at the five repetitions that a published figure needs, the first campaign is about 640 rig-hours and the need with the soak of one major is about 3,200 machine-hours, about 3,560 with Citus and the targeted scenarios on both majors; the ceiling is the owner's number and the gap is put to the owner again (design 18, `R-P17-1`); (4) "each product at its lowest documented setting" is what F1 means in practice, because the two floors differ; the design adds a table at equal detection time and counts failovers nobody asked for. A safety finding of a campaign is stated in the guide and the changelog and its fix is tracked, whatever the owner decides about publishing its figures. The decisions of this record are not changed.

Note of 2026-11-30 (second round of the owner's answers): **The spend ceiling is now about 2,300 machine-hours** (question R-P17-1, the option "About 2,300 machine-hours: headline cells at five repetitions"), replacing "about 1,640" in the Decision and the Consequences above, which was set against a table of three repetitions. The ceiling funds the headline cells at five repetitions (W1 and W2a at both sizes, W3, W5 and W6 at the in-memory size, W7 at three repetitions, the failover tables with ten failovers per cell, the rig qualification), the soak on one major, the targeted scenarios and 100 switchover repetitions on both majors, and the backup-on variant below; it does **not** fund Citus (later, with more money), W2b, the large size of W5 and W6, W4, or any re-run after a fix. Everything else is marked internal and is not published. The cost: the decision on two sizes holds in full only for W1 and W2a. **One variant of the write workload with backup and archiving on** and the repository reachable is added to the first campaign (R-P17-3, "Add the backup-on variant only"); no workload is added for phases 21 to 24. The other decisions of this record are not changed.
