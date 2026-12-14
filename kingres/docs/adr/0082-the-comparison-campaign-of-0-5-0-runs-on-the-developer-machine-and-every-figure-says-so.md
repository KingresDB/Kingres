<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0082: The comparison campaign of 0.5.0 runs on the developer machine, and every figure says so

- Status: Accepted
- Date: 2026-12-13
- Source in architecture.md: "Phase 17: benchmarking, chaos testing and performance"; decided by the project owner on 2026-12-13; replaces for release 0.5.0 the part of [ADR 0056](0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md) (decision `P17-B1`) that allows published figures only from rented dedicated machines
- Number: 0082 (renumbered at the merge, because phase 16 took 0081 on its own branch)
- State of the campaign (2026-12-14): **the campaign has not been run and no figure exists.** The tooling is built and the campaign waits for the owner's permission: every script that starts a system, a cluster, a load or a fault refuses without the owner's go-ahead file (`rig/go-ahead.sh`). Read the decisions below as the plan of a campaign that is still to be run; nothing in this ADR is a result.

## Context

[ADR 0056](0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md) decided on 2026-11-30 that figures are published only from four rented dedicated machines, and release 0.4.0 therefore shipped only the correctness chaos campaign (design, "The scope of phase 17 in 0.4.0"). No machine has been rented. The owner decided on 2026-12-13 that release 0.5.0 must carry phase 17 (benchmarking and chaos testing against PostgreSQL with Patroni) and that it is run on the developer machine, which is one Windows 11 computer with WSL2.

The design says what is lost by that (section 5.3, "It cannot"): the clients, the servers and the disk of one campaign share one CPU package, one memory and one virtual disk that lives on a Windows drive; the network is a virtual bridge and not a network; other work of the developer runs on the same machine; and the WSL2 kernel offers no faults of the host (no `tc`, no `iptables` of the host, no power loss). A figure from such a machine says how the systems compare on that machine, not what a deployment would show.

## Decision

1. **The whole comparison campaign of phase 17 runs on the developer machine for 0.5.0**: the workloads, the failover tables, the measurements of bucket moves, the chaos runs and the soak, against PostgreSQL with Patroni (S2) and the other systems of the design (S1, S3, S4) where they can run there. Citus (S5) and the workloads W9 and W10 to W13 are run only where the plan of the campaign says so; what is not run is listed in the campaign file (design 14.1, H11).
2. **Every figure carries a plain label: one developer machine, WSL2, not dedicated hardware**, and the hardware description that design 5.1 point 9 asks for (CPU model and threads, memory of the machine and of the WSL2 virtual machine, kernel, the disk and the file system that hold the data, the limits and the CPU pinning of every container, the load of the machine at the start and at the end of a run). The label is part of the `limits` paragraph of the campaign (H11) and of the setup line under every table (H1). A figure without it is not printed by `report`.
3. **The campaign is run in an exclusive window**, with no other heavy job on the machine. A run whose context line (load average, processes of other work, memory) shows other work is marked invalid, not corrected (H5, H9). Preparation, validation runs and correctness chaos need no window and use one heavy slot.
4. **The systems are containers of one docker bridge network, one system at a time**: the PostgreSQL of S1 and S2 is the PostgreSQL of the release image of the product (the same source and the same configure flags as the servers of S3 and S4, design 6.1), without any KingresDB extension in `shared_preload_libraries`; S3 and S4 are the release image itself. A fault is a docker operation on a container the harness named (pause, kill, disconnect from the network), never a change of the network or the clock of the WSL2 machine (design 5.3 rules 7 and 8 stand).
5. **The owner still decides for each campaign whether it is published (`P17-P1`)**; the review of the baseline configuration by an outside expert (`P17-P2`) still gates the first publication of S2 against S4. This decision publishes nothing by itself, and the campaign tooling publishes nothing: it produces the results and a draft report.
6. **Dedicated machines may come later with the same tooling.** The scripts take their sizes and limits from the environment, and the run descriptor records the rig tier; a later campaign on rented machines is a new campaign with its own file and does not reuse the figures of this one.
7. **What stays**: H1 to H12 (a figure with its setup and its spread, the settings gate, correctness before speed, no TPC claim, the limits paragraph), the safety contract of 5.3 for everything that runs outside containers (the budget file system, the watcher, private installs, no change of the host network), and the rule that a bottleneck found by the campaign is a finding with evidence and not a change made to improve a figure (15.1 to 15.4).

## Consequences

- The comparison is cheaper and can be repeated, and the owner has figures for the 0.5.0 decision. It is also weaker: the absolute numbers belong to this machine, the client and the servers compete for the same CPU package (the containers are pinned to disjoint CPU sets and given memory limits to reduce that, not to remove it), and a noise bound measured on this machine (an A/A run, H6) is larger than on dedicated hardware. A verdict "faster" or "slower" is printed only when the ranges separate and the difference is above three times the noise bound measured here.
- The sizes follow the memory of a server container (6 GB), not of a 32 GB host: *fits* means the data of one server is at most half of its `shared_buffers`, *spills* means at least three times the memory of its container. The sizes of the design table are scaled and the scaled values are written in the campaign file.
- The campaign cannot run while other agents run cluster tests or builds on the machine; the main session grants the exclusive window.
- The faults available are those of containers: a power loss of a server is a `docker kill` of its containers, not a loss of the page cache of a host; the network faults are a disconnect from the docker network of the container. The result says so.
- This ADR changes one sentence of ADR 0056 and none of the product.

## Not decided here

- Whether the campaign is published, in whole or at all (`P17-P1`, per campaign).
- The scaled campaign (cells, repetitions, durations): it is proposed in the design note of 2026-12-13 and is the main session's decision to confirm.
