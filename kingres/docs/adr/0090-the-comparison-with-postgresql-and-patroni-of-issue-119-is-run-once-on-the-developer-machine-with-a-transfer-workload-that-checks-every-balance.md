<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0090: The comparison with PostgreSQL and Patroni of issue 119 is run once on the developer machine, with a transfer workload that checks every balance

- Status: Proposed
- Date: 2026-12-22
- Source in architecture.md: "Phase 17: benchmarking, chaos testing and performance"; owner decision of 2026-12-22 for release 0.6.0 (the pause of phase 17 is lifted for this one comparison campaign, on the developer machine under WSL2, every figure labelled "one developer machine, WSL2, not a production benchmark"); builds on [ADR 0082](0082-the-comparison-campaign-of-0-5-0-runs-on-the-developer-machine-and-every-figure-says-so.md)
- Number: 0090 (the range of the agent that prepared the campaign)

## Context

Issue 119 asks the project to publish, with the comparison of KingresDB against PostgreSQL and PostgreSQL with Patroni, a reproducibility package that an independent team can rerun in part, and to include one workload: a rebalance (a weight change, and the addition of a live node) under a transfer load whose invariants are checked per row, not only in total. The tooling of phase 17 existed (systems S1 to S4, the pgbench workloads, a register workload for failover, the orchestrator, the draft report) but had no transfer workload, no measure of restored redundancy, no rebalance workload under a client load, and a record of the build that did not name digests or the complete set of Python packages of the Patroni image.

## Decision

1. **One comparison campaign runs, once, on the developer machine** (S1 PostgreSQL, S2 PostgreSQL with Patroni, S3 one KingresDB server, S4 a KingresDB cluster of three servers), on the 0.5.6 release image of PostgreSQL 18, with the plan `kingres/bench/campaigns/issue119.plan`. Every figure carries the label of ADR 0082 and of the owner. Every other benchmark, chaos or failover campaign stays paused. The campaign is scheduled by the main session in an exclusive window; the project owner still decides whether its results are published.
2. **The headline pair is S2 against S4**: the same number of copies of a row (two) with a synchronous standby, the same limits per container (6 GB, 5 CPUs), the same PostgreSQL build and settings file, TLS 1.3 and SCRAM on the clients. S4 has three data containers and S2 two: the report says so beside every comparison. The assumptions of each system (replication, commit durability, isolation, behaviour when the standby is lost, failover timers, injected faults) are written in a table of the package, and the capabilities with no equivalent in a baseline (moving data online, adding a server to the data path, transactions across shards) are reported as "no equivalent".
3. **A transfer workload, W9**, with a unique reference per transfer, retries with the same reference, and checks after the run: no duplicate reference, every acknowledged transfer present and unchanged, no refused transfer present, no transfer present that was not sent, every wallet's balance equal to its start plus the transfers that touch it, and the total. A transfer that ended without an answer is `unknown` and may be present or absent; it is never read as a failure or as a success. A violation makes the cell invalid. The checker is tested with mutants.
4. **Events of a run are read from `/proc/uptime`**, the clock the load runs on, and never from the wall clock. A pilot found the wall clock of the WSL2 machine 5 percent fast against the monotonic clock (30 s of `sleep` took 31.5 s of wall time), so an event stamped with the wall clock lay 2.9 s away from the load's own times 44 s into a run.
5. **The figures of a rebalance or a failover are cut into the windows before, during and after the event**, with throughput, p50, p95 and p99 latency, retries and errors in each, the time to the first acknowledged transfer that started after the event, the longest time without one, the time until the rate is back, and, for a failover, the time to restored redundancy (read once a second from the system's own readiness, from the fault and from the repair).
6. **The record of a run is complete and measured**: the image of the build by id and registry digest, the versions of PostgreSQL and the client tools, the etcd image by digest, the complete `pip freeze` of the Patroni image (installed under `systems/patroni-constraints.txt`), the hashes of the settings file and of all scripts, the repository revision, the Docker version and the machine description, written to `label.txt` of the result directory.

## Consequences

- The comparison is repeatable by another team in part (a smoke profile with expected correctness results, about 30 minutes) or in whole (about 13 hours of an exclusive machine).
- The failure injection is container-level and the power-off row measures how fast the control plane reacts, not what a power failure does to unflushed data; the package says so. S2's failover timers can be set below S4's 30-second floor, which favours S2 in the detection time; the report prints both floors and the defaults.
- A pilot (a few minutes per system, marked invalid by construction) proved the pipeline and found the faults above; it gives no figure.
- The Patroni baseline configuration has not been reviewed by an outside expert (decision `P17-P2` of the design). A published comparison says so until it is.
- The tables of W9 and W10 have 12 buckets, as in the issue; the pgbench workloads use the default bucket count of the database (128).

## Not decided here

- Whether the results are published, and where; the dates of the exclusive window; whether the other cells of `dev-wsl2.plan` (the six pgbench workloads with their joins and analytics, the bucket moves) run as well.
