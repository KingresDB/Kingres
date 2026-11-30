<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Design of phase 17: benchmarking, chaos testing and performance

Status: design, written 2026-11-29, revised the same day after an independent review (the review's findings were each checked against the code), and brought into line with the owner's decisions of 2026-11-30 (section "Owner decisions of 2026-11-30" below; [ADR 0056](../adr/0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md)). Nothing of it is built. **Phase 17 is the last item of release 0.4.0 (T1, made concrete on 2026-11-30, [ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)): it runs when phases 22, 23 and 24 and every earlier phase planned for a release are finished, before 0.4.0 is released, on 0.4.0's code** ([architecture.md](../architecture.md), "Phase 17"). The questions of section 21 are answered; what is still open is listed there. Everything still marked **[Recommendation]** is a proposal inside a decided frame, and everything marked **[Needs verification]** is a statement that the sources read for this document could not settle, with the check that settles it.

The owner's words when the phase was asked for: benchmarking and speed improvement after release 0.3.0; benchmarks run as different tests on "a simple cluster with Patroni and a Kingres cluster"; chaos testing to prove failover; measurements of rebalancing (WAL produced and duration); hybrid and columnar benchmarks.

## Owner decisions of 2026-11-30

The owner answered the 16 questions of this phase on 2026-11-30 and settled two corrections the same day. Each decision is built into the sections named in the last column. Where the owner chose the recommendation, it is now a decision; where he chose another option, the mechanism, the numbers and the build order were changed, and the cost is stated where the design used to argue for the other option.

**Two corrections settled after the questions page.**

1. **The laptop builds the tooling and runs correctness chaos, within a hard disk budget of 4 GiB (L1); the published figures come from rented dedicated machines, within the spend ceiling of B6.** The answer to B1 ("developer machine only") is read in this sense: the developer machine is where the tooling is built and the correctness runs are made, and it is never the source of a published figure.
2. **Phase 17 comes last** (T1, with the owner's note, made concrete on 2026-11-30): it is the last item of release 0.4.0, which carries phases 22, 23, 24 and 17 ([ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). It runs when every other phase of 0.4.0 and every earlier phase planned for a release are finished, so that the tests run on the finished product, up to and including phase 24; 0.4.0 is released after it is done, and its figures are of 0.4.0's code.

| Id | Decision | Where it applies |
|---|---|---|
| P17-B1 | The developer machine builds the tooling and runs correctness chaos; published figures come only from four rented dedicated machines (not borrowed or bought), within the ceiling of B6 | 5.2, 5.3, 12.1, 18 |
| P17-B2 | `pgbench` with the project's own scripts and a Go driver; `fio` and `sysstat` only to describe the hardware; no other benchmark program | 6.4, 8.0 |
| P17-B3 | Citus is measured as a fifth system S5, **after the first campaign**, for the transactional, join and analytic workloads (W2a to W6) only | 6.2, 18, 19 (step 10b) |
| P17-B4 | Two data sizes (*fits* and *spills*) for the main workloads W1, W2a, W2b, W5 and W6; the other workloads run at *fits* only | 8.0, 8.1, 18 |
| P17-B5 | A feature without a measured use stays and is labelled "not shown to help for this use" in its README and the guide, and is reviewed after each release | 11 |
| P17-B6 | A ceiling of about 1,640 machine-hours (the first campaign and the chaos soak on one major); the second major gets the short correctness chaos and the sentinel set only | 12.9, 18 |
| P17-C-a | The chaos harness is written in Go next to the cluster tests, with the project's own per-key linearizability check; no Jepsen and no linearizability library | 13.2, 19 (step 14) |
| P17-C-b | Chaos runs use the benchmark rig, one after the other, never together | 12.1, 18 |
| P17-C-c | S2 (Patroni) is run only through the failover workload W8, for its time to recover and its lost writes, and not through the random runs or the full nemesis list | 6.2, 12.1 |
| P17-C-d | 30 runs of 4 hours per soaked major with distinct seeds, at least 150 automatic failovers, every fault class at least 20 times, the targeted scenarios on both majors, 100 clean switchover repetitions on an unloaded rig, zero violations of C1 to C5 and of the stale-read check, plus 10 runs beyond the safe fault budget | 12.9 |
| P17-F1 | The headline failover comparison is **matched at the lowest documented settings** of each product, with the defaults printed beside it, every setting stated | 6.2, 12.7, 15.5 |
| P17-L1 | Chaos runs on the laptop are allowed, with a hard budget of **4 GiB** (not 8 GiB) | 5.3, 12.1, 17, 19 (steps 3 and 4) |
| P17-P1 | **The owner decides for each campaign** whether it is published; a campaign that is not published is still recorded in the work log | H9, 14.4 |
| P17-P2 | Published tables name Patroni and Citus; a named outside expert chosen by the owner reviews the baseline configuration before the first publication | H12, 14.4, 19 (step 12) |
| P17-R1 | A regression found by the sentinel set is a finding; the owner decides for each release whether to ship, fix first or waive it with a reason in the changelog | 15.5, 19 (step 16) |
| P17-T1 | Phase 17 is the last of all phases and the last item of release 0.4.0 (with phases 22, 23, 24), run when the others are finished and before 0.4.0 is released; 0.4.0 is released after it | status line, 9, 19 |

**Where the decisions differ from the recommendations, and what that costs.**

- **L1, 4 GiB instead of 8 GiB.** The Tier 0 sizes and workloads were cut to fit (5.3): smaller write-ahead log limits, smaller data caps, and a cluster of three `kingresd` processes with **two** groups (four PostgreSQL instances) in place of three groups (six). The six-instance cluster does not run on the laptop. What the laptop therefore cannot measure or cover is stated in 5.3 ("What 4 GiB cannot show"): fewer scenarios run there, and a scenario that needs a third group runs only on the rented rig.
- **P1, the owner decides each campaign** instead of publishing everything valid. The design's rule "unfavourable results are published as well" is replaced (H9, 14.4). The cost is plain: there is no standing rule to point to if a result is questioned later. What still holds whatever the owner decides: a published figure always carries its setup and its spread (H1 to H3, H11), and a campaign that is not published is still recorded in the work log.
- **T1, last of all phases** instead of 0.4.0 and 0.5.0 as first proposed; on 2026-11-30 the owner made it concrete: the last item of release 0.4.0, run at its end. No release date is pressed, and no promise is made to the outside critics; the phase's place in the roadmap moves to the end. The measurements of phase 20 that this phase was to share stay with phase 20 and are made in 0.3.0 (section 9).
- **C-c, S2 only through the failover workload** instead of the same nemeses. The comparison covers the headline question (time to recover, lost writes) and is cheaper; it does not show how Patroni behaves under the random schedules, and the result says so.
- **B3, Citus after the first campaign** instead of from the start. The first campaign is not delayed by the Citus installation and review; the answer to "how does scaling out compare" arrives later.
- **F1, matched at the lowest documented settings** as the headline. The comparison shows the mechanism; a user on defaults must read the second table to see their own case.
- **B6 with C-d.** C-d asks for the soak per major and B6 pays it for one. The statement for the second major carries its lower number of runs and its weaker bound; whether the default of automatic failover may be switched on for it on that statement is open (21.1).

**Because phase 17 comes last,** three things follow. The facts of section 3 (file names and line numbers of the tree of 2026-11-29) are **re-checked against the code of the day the build starts**, and every item of 21.3 is closed or re-opened then. Phase 20 makes its measurements first and creates `kingres/bench/` (section 9). And phases 21 to 24 add things this design does not measure; whether workloads for them are added is an open point (21.1).

## Contents

1. Sources read
2. Scope, decisions, what the phase does not do, and the sections of the usual list that do not apply
3. Facts checked in the repository, and facts about PostgreSQL and third-party tools
4. The honesty rules (each with its mechanism and its test)
5. The machines
6. The systems under test
7. The harness: layout, run descriptor, phases of a run, collectors
8. Workloads W1 to W13
9. What phase 20 measures, and how the two phases share workloads
10. Part 1b: the measurements of bucket moves (W7)
11. Part 1c: analytics, columnar, hybrid, sketch, time partitions (W11 to W13)
12. Part 3: chaos testing
13. The history checker and the checks C1 to C5
14. Results: storage, comparison, publication
15. Part 2: performance work
16. Failure table of the tooling
17. Test plan of the tooling
18. Cost and time of the runs
19. Build order
20. Alerts, metrics, audit, roles, upgrade (nothing to add), CLI
21. Open points (the questions are answered; what is still open)

## 1. Sources read

In the repository (read worktree of branch `kingres-18`):

- `kingres/docs/architecture.md`, "Phase 17" (systems S1 to S4, workloads W1 to W9, tasks 3a and 3b, Part 2, Part 3, checks C1 to C5, decisions B1 to B5 and C-a to C-d), and the neighbouring phases 18, 19 and 20.
- `contrib/kingres_columnar/perf/perf.sh` and `shapes.sql`; `contrib/kingres_columnar/README.md` (settings table); `contrib/kingres_shard/README.md` (quick start, SQL interface, settings, "Moving buckets and rebalancing", "High availability", "The repartitioned join"); `contrib/kingres_ledger/README.md` ("Cost"); `contrib/kingres_sketch` and `contrib/kingres_timepart` (directories).
- The cluster test harness of the control plane: `kingres/control-plane/internal/clustertest/clustertest.go`, `faults.go`; the fault hook `internal/fault/fault.go`; the configuration `internal/config/ha.go`; the instance renderer `internal/instance/render.go` and `managed.go`; the client entry point `internal/clientproxy`; the lease manager `internal/lease/manager.go`; the automatic failover decision `internal/failover/auto.go`; the table of bucket moves in `contrib/kingres_shard/kingres_shard--0.10.sql`.
- `kingres/docs/adr/0021-failover-in-kingresd.md`; `kingres/docs/design/shard-phase4.md` (lines 430 to 445), `phase8-atomic-visibility.md` (sections 9.1 and 11), `kingres/docs/guide/limitations.md`, `kingres/docs/guide/operator-guide.md`, `kingres/docs/dev/repository-layout.md`, `testing.md`, `getting-started.md`.
- `kingres/dev/ext.sh`, `ext-majors.sh`; `kingres/packaging/deb/build-deb.sh`.
- PostgreSQL 18.7 in the tree: `src/bin/pgbench/pgbench.c` and `doc/src/sgml/ref/pgbench.sgml`, `src/backend/commands/sequence.c`, `src/backend/catalog/system_views.sql`, `contrib/pg_buffercache`, `contrib/pg_prewarm`, `src/interfaces/libpq/fe-connect.c`.
- The phase 20 design in its working copy, section 24 ("Measurement plan", experiments E1 to E11), read only to share workloads (section 9).

Not read, because no tree contains it: Patroni, etcd, Citus, Jepsen, Porcupine, `tc`, `iptables`, `dmsetup`, `fio`. Statements about them are from general knowledge and are marked.

## 2. Scope, decisions, what the phase does not do

### What the phase delivers

1. **A benchmark harness** in the repository (`kingres/bench/` and a Go part under the control plane) that installs the four systems S1 to S4 from scripts, loads data, runs the workloads, records the setup and the raw results, and compares two runs.
2. **Measurements** of the workloads W1 to W13, among them the two the owner named: the cost of moving buckets (WAL bytes and duration, section 10) and the hybrid and columnar workloads (section 11).
3. **A chaos harness** that injects the faults of section 12 on a cluster, records what every client was told, and checks C1 to C5 and the two measurements (time to recover, errors seen by clients).
4. **The rules by which a measured bottleneck becomes a task** and by which a performance change is accepted (section 15), and the rule by which results are stored and published (section 14).

### Decisions this document implements

- The roadmap of phase 17 (recommendations B1 to B5, C-a to C-d), now decided by the owner on 2026-11-30 (the table above; [ADR 0056](../adr/0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md)). The decision ids `P17-B1` to `P17-T1` are those of the question file.
- ADR 0021 (failover in `kingresd`, no Patroni shipped) and ADR 0022 (the complete scan stays) are not touched. Patroni and etcd are installed on the benchmark rig only.
- The standing conditions of the project: no build service and no hosted CI (every run is started by a person on a machine), both PostgreSQL majors from one source, no core patch, no duplicate of a job KingresDB already does.

### What the phase does not do

- It does not claim a result of TPC-C, TPC-H or any other published benchmark. The workloads are "in the shape of" them (section 8). The TPC data generators and kits are not used (their licence terms are not checked and are not needed).
- It does not change the failover, the leases, the router or the extensions. A defect that the runs find is fixed as an ordinary change with a deterministic test, outside this phase's deliverables (section 15 and 12.9).
- It does not add a console page, a REST path, a setting, a migration of the system database, a task, an alert or an audit event. A benchmark is a tool run by a person on a rig; it is not a feature of the product.
- It does not run in the local test suite (`testing.md` rule 4: tests use no network and no fixed machine; a benchmark needs both). Only the self-tests of the tooling run locally (section 17).
- It does not measure the memory warm-up, the memory profiles or the WAL directory move of phase 20 (section 9).
- It does not compare with a sharded system other than KingresDB until the first campaign is done; Citus then joins as S5 for W2a to W6 only (`P17-B3`, decided).

### The sections of the usual list that do not apply

- **Data model (migrations of the system database): not applicable.** The results are files; no table of `kingres_cp` is added. No migration number is used, so there is nothing to take turns on.
- **Settings of the product: not applicable.** The tools have command-line options and a run descriptor (section 7); the product gets no setting.
- **REST contract draft and internal API: not applicable.** The rig talks to the REST API that exists (topology, tasks, rebalance) and adds no path. `kingres/api/openapi.yaml` is unchanged.
- **Tasks (durable tasks of the manager leader): not applicable.** A benchmark run is not a product task; it never shares a subject with an administrator's operation because it runs on a rig that is not in production.
- **Console: not applicable.** **`kingres-cli`: not applicable** (no REST or operator change; the rule "every REST or operator change also goes into `kingres-cli`" has nothing to carry). The tool `kingres-bench` is a developer tool and is not packaged (section 7.1).
- **Alerts, metrics, audit, roles: not applicable** (section 20 says so in one place).
- **Upgrade and mixed versions: not applicable to the product.** What is needed is the comparison of two product versions in one result store (section 14.3).

What this document has in place of those sections: the rig and its fairness rules (5, 6), the harness and the run descriptor (7), the workloads with their exact commands (8 to 11), the nemeses, the history, the checker and the randomisation (12, 13), the result store and the publication rules (14), the rule from a finding to a task (15), the failure table, the self-test plan, the cost and the build order.

## 3. Facts checked

### 3.1 In this repository

Numbered; the file and the line (or section) are given. A line number is for the tree read on 2026-11-29.

- **F1.** There is no cluster benchmark. `contrib/kingres_columnar/perf/perf.sh` is the only performance script: its own throwaway server with `shared_buffers = 1GB` and `fsync = off` (lines 8 and 9, 60 and 61), "nothing is asserted" (line 9), three runs per query (line 31), and the columnar table is "always read with a serial scan" (lines 19 and 20). No result of a run is recorded in the work log, the reviews or the designs (the roadmap says so; this design did not search the work log again, **[Needs verification]** with `git log -S` on `perf.sh` results before the first columnar run).
- **F2.** The cluster test harness starts several `kingresd` processes on one machine, each with its own loopback address `127.0.0.<n+2>` and its own ports (`clustertest.go` lines 1 to 9 and 52 and 115). It needs `KINGRESD_BIN` and the PostgreSQL installation (`Available`, line 46). Everything is driven through the REST API, as an operator would. Because all servers share one machine's CPU, memory and disk, it can show correctness and not throughput.
- **F3.** The fault hook of `kingresd` is "TESTS ONLY" and is switched on by the option `-fault-dir` (`config/ha.go` lines 69 to 72 and 199 and 200; `cmd/kingresd/main.go` line 187 builds the hook from it). Its file `faults.json` (`fault.go` lines 35 to 80) can block outbound and inbound calls to listed servers, step the clock of the lease manager (`clockOffsetMs`), delay named steps, end the process at a task step or a ledger write, and make the failover task fail or pause at a named step. Its `Isolate` cuts only the calls of `kingresd` in `peerclient` and `internalapi`. It does not cut PostgreSQL replication or client connections. `Node.Pause` is SIGSTOP of `kingresd` only (`faults.go` lines 41, 58, 84). Consequence for this design: the hook must **not** be switched on in a build or a package that is benchmarked or soaked, and the network faults of a real rig are made by the operating system (section 12.4).
- **F4.** Leases: duration 10 s, renewal every 2 s, margin 3 s; the last streaming standby of a group stays in `synchronous_standby_names` for 30 s after it becomes unreachable (`StandbySyncGrace`); an old primary that waits to be rebuilt counts as a planned standby for 30 minutes (`StandbyReplaceAfter`); a physical slot warns at 1 GiB and is dropped at 4 GiB (`config/ha.go` lines 89 and 90). `Clock.Mono` is used for lease validity (`lease/manager.go` lines 477 and 616), so a wall-clock step must change nothing about leases; the test `TestWallClockStepChangesNothingForLeases` exists (roadmap). **Automatic failover is a decision about a server, not about an instance** (`internal/failover/auto.go`): it is off by default; it starts a failover only for a server that is dead (silent for at least the **effective timeout** `max(timeoutSeconds, 3 x failure-timeout)`; `timeoutSeconds` has a **minimum of 30** and `failure-timeout` defaults to 10 s, so the effective timeout is at least 30 s; `openapi.yaml` lines 13005 to 13012, `config/ha.go` line 88, `auto.go` lines 31 to 33), only while the deciding server hears a majority and the group has a ready standby, **not within a fixed 5-minute cool-down** of the group (`AutoCooldown`, `auto.go` line 69; a manual failover is exempt), and **not after `maxCount` automatic failovers** (1 to 100) until `resetAutoFailoverCounter` (role `kingres_admin`, `openapi.yaml` line 3121) or a rebalance resets the counter (`auto.go` line 90). The contract examples show `timeoutSeconds` of 120 and 60 (lines 3933 and 3968); the default value is **[Needs verification]**.
- **F5.** Every instance that `kingresd` creates is rendered with `wal_level = logical`, TLS 1.3 when certificates are set, `password_encryption = scram-sha-256`, `logging_collector = on`, no statement text in the log, and the parameters `synchronous_standby_names`, `synchronous_commit`, `wal_level`, `hot_standby` and others are **managed** and cannot be changed by hand (`instance/render.go` lines 250 to 300; `managed.go` lines 64 to 99). `max_connections`, `max_prepared_transactions`, `shared_buffers`, `effective_cache_size` and `maintenance_work_mem` are derived from the memory quota of the server and may be overridden (`managed.go` lines 103 to 107). The durability of each database sets `synchronous_commit` (`ALTER DATABASE ... SET`, `managed.go`). Consequence: a fair baseline must run with TLS 1.3 and SCRAM and `wal_level = logical` too (section 6.3), and the common settings of KingresDB are applied through the override mechanism and the settings of phase 13, not by editing files.
- **F6.** The extension needs `max_prepared_transactions` above zero on every node, one PostgreSQL major and one extension version on all nodes, and, for the "no loss" guarantees, `synchronous_standby_names = 'ANY 1 (...)'` on every primary whose group must not lose a commit; without a synchronous standby a failover can lose a committed transaction's part and the extension records it (`kingres.dtx_incident`, `check_cluster()`) (`contrib/kingres_shard/README.md`, "High availability", guarantees 11 and 12).
- **F7.** A bucket move runs on the map group primary as `kingres.move_bucket(colocation_id, bucket, target_group)` in five phases recorded in `kingres.bucket_move.phase` before the action they announce: preparing, copying (standalone tables on the target, a publication and a logical slot on the source, a subscription on the target with the initial copy), catching up (until the marker row has made the round trip), switching (one two-phase transaction; writers of **every** bucket of the group's tables wait, readers go on, on the source (SHARE, then ACCESS EXCLUSIVE for the detach) and on the target (SHARE ROW EXCLUSIVE), `shard-phase4.md` line 433 says "blocked on both nodes"; lock attempts of at most a tenth of `move_switch_timeout`, default 10 s, with pauses doubling from 0.2 s to 10 s, at most `move_switch_attempts`, default 20), cleaning (the orphan tables are dropped after `move_cleanup_delay`). The slot holds WAL on the source until the move ends. Moves of different buckets may run together; the control plane runs one move at a time (`README.md` "Moving buckets and rebalancing", "What a move does", "What a move blocks, and for how long"; roadmap task 3a).
- **F8.** The only measurement of a move found: `t/027_move_under_load.pl` (three writers, four moves, one machine, an assertion build) saw a move take about 0.2 s, about 1.6 s with one lock cycle, the longest statement 1.0 s (`design/shard-phase4.md` lines 435 to 441). It is a test run. No measurement of WAL, disk, throughput or latency effect of a move exists.
- **F9.** The existing fault coverage that this phase must not duplicate: failover, switchover, map group failover, lease, fencing and standby tests in `clustertest` (92 files; 26 by name on those topics, per the roadmap), `rebalance_failover_test.go`, `rebalance_faults_test.go`, `t/028_move_faults.pl`, `t/054_failover_move.pl`. `guide/limitations.md` line 35 says that two failures at once and a failure during a rebalance are not tested on a cluster and that there is no cluster benchmark and no random chaos run; line 36 says that under heavy machine load a planned switchover of the map group can be given up and rolled back (`switchover_unproven`).
- **F10.** `ADR 0021` accepts as its main cost that the safety of failover rests on code written for this project, and names partition and clock tests, paused processes and clock steps as the way to address it. The phase 8 design plans a Jepsen-style harness P8-T with node crash, network cut between groups, wall clock steps, process suspend, and a checker (`phase8-atomic-visibility.md` section 9.1 and the harness item in section 11); the roadmap says this phase builds the general harness and phase 8 runs on it, or extends it if P8-T comes first.
- **F11.** There is no atomic read across groups: a statement that spans groups reads each at its own snapshot, so a reader can see a distributed transaction on one group before another (`guide/limitations.md` line 9, [ADR 0009](../adr/0009-two-phase-commit-no-global-snapshot.md)). Therefore the checker of this phase checks the guarantees that exist (section 13.1), not serializability.
- **F12.** The client entry point `kingresd` offers is a byte-for-byte forwarder to the instance it chooses (`clientproxy` package comment, lines 1 to 12). A client may also connect to any instance's port; every node routes and forwards statements itself (`README.md` quick start: "from any node"). Both paths are measured as separate variants (section 8.0).
- **F13.** The repository layout allows new directories only below `kingres/` (`repository-layout.md`). There is no `kingres/bench/` and no `kingres/test/`. The phase 20 design names a driver "in `kingres/test`", which does not exist either; section 9 settles one place.
- **F14.** The documents say that `kingres_ledger`'s only recorded cost is that of `ledger_attest` ("Cost", README line 1457, in words: one Ed25519 verification, one row of about 250 bytes, a few milliseconds per key per session); the cost of ledger writes in general (WAL, throughput, block building, publication) is not measured anywhere found.
- **F15.** The development machine is Windows 11 with WSL2 and Ubuntu 24.04 (`getting-started.md` lines 6 and 15); the project has no build service; the C: drive is limited. A run that fills C: stops WSL (the owner's recorded rule: check free space on C: and in WSL, clean the Go cache and finished scratch areas, cap fuzzers).
- **F16.** `pgbench` of the tree: option `--failures-detailed`, `--max-tries` (retries only of serialization and deadlock errors) and `--verbose-errors` exist (`pgbench.c` lines 6753 to 6755); the built-in scripts are `tpcb-like`, `simple-update`, `select-only` (lines 785 to 813); the default initialisation steps are `dtgvp` (line 163); an option to continue after any error is not in this tree (searched for `continue-on-error`, none). pgbench is not mentioned in the packaging directory (`grep` of `kingres/packaging` found nothing); whether the package installs it is **[Needs verification]** (`dpkg -L` of the built package), and the harness builds its own pgbench of the same source on the client machine anyway.
- **F17.** `kingres_columnar` settings relevant to the measurements: `compression` (auto: zstd, else lz4, else pglz), `compression_level` 3, `stripe_row_count` 150000, `chunk_row_count` 10000, `write_buffer_memory` 128MB (`README.md` lines 119 to 123). The parallel scan of the extension exists (README "Parallel scan") and `perf.sh` does not measure it (F1).
- **F19.** The cluster test harness starts `kingresd` with `-allow-no-watchdog` when `kingres-watchdog` is not found next to the binary or in the PostgreSQL directory (`clustertest.go` lines 164 to 179); the flag is for tests and development machines only (`config/ha.go` lines 62 to 66). The watchdog is what stops a primary whose lease ran out while `kingresd` is dead or hung. Without it N2 and N9 leave a primary that lost its lease running, and a probe would report a split brain that is an artefact of the missing program.
- **F20.** `kingres.bucket_move` has the columns `phase`, `detail`, `slot_name`, `started_at`, `updated_at`, `finished_at`, `cancel_requested`, `cleanup_after` and others, but **no per-phase timestamps** (`kingres_shard--0.10.sql` lines 1122 to 1137); `move_cleanup_delay` defaults to 10 minutes (`README.md` line 1112). The control plane runs one move at a time (`openapi.yaml`, the rebalance operation: "This version runs one move at a time").
- **F21.** The cluster loads `pg_stat_statements` on every instance as part of its own preload list (`instance/managed.go` line 64; `configfile.go` lines 206 to 222); physical replication is rendered with `sslmode=verify-full` (`instance/render.go` line 460). A baseline without them differs from the product in work done on every statement and in the cost of every replication byte.
- **F18.** Release process and branches: [dev/releases.md](../dev/releases.md); results published for a release go with that release. Tags are made only for releases (the owner's rule), so a benchmark campaign has **no tag of its own**; its identity is the run id and the commit.

### 3.2 About PostgreSQL 18.7 (from the tree)

- **P1.** `pg_stat_wal.wal_bytes` exists (`system_views.sql` line 1199): the WAL bytes generated by an instance since its statistics reset. `pg_replication_slots` has `wal_status` and `safe_wal_size` (lines 1033 and 1034) besides `restart_lsn` and `confirmed_flush_lsn`. `pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)` is the WAL a slot holds.
- **P2.** `pgbench` in rate mode (`-R`) measures the latency of a transaction from its scheduled start and reports the schedule lag (`pgbench.sgml` lines 616 to 683); a closed-loop run (no `-R`) hides queuing (coordinated omission). The harness therefore runs both kinds (section 8.0).
- **P3.** `pg_buffercache_evict_all()` exists in the tree (`pg_buffercache--1.5--1.6.sql` line 41), so the shared buffers of an instance can be emptied without a restart; the operating system cache is emptied separately (`/proc/sys/vm/drop_caches`, general knowledge, root only). `pg_prewarm` is in the tree (`contrib/pg_prewarm`). Both are upstream and are used identically on all systems.
- **P4.** Sequences: `nextval` logs `SEQ_LOG_VALS` (32) values ahead, so after a crash or a promotion the sequence resumes at the logged value and skips, never repeats, provided the WAL record reached the new primary (`sequence.c` lines 58 and 707 to 738). Check C5 is built on this (13.6).
- **P5.** libpq supports several hosts in one connection string, `target_session_attrs` and `load_balance_hosts` (`fe-connect.c` line 383 for `load_balance_hosts`; `target_session_attrs` is a documented libpq option, **[Needs verification]** on the tree's `libpq.sgml` before use). The harness uses these for S2 (primary found by the client) and S4 (load spread over servers) so that no proxy is added to either side.

### 3.3 About third-party tools (general knowledge, to be verified at build time)

- **T1 [Needs verification].** Patroni (Python) keeps the leader key in a distributed store (etcd, Consul, ZooKeeper or Kubernetes); its defaults are about `ttl` 30 s, `loop_wait` 10 s, `retry_timeout` 10 s; `synchronous_mode` makes it manage `synchronous_standby_names`, `synchronous_node_count` sets how many; without `synchronous_mode_strict` it falls back to asynchronous when no standby is available. The exact names and defaults of the pinned version are read from its documentation when the rig is built; they are recorded in the run descriptor.
- **T2 [Needs verification].** etcd is a Raft store; its disk latency (fsync of its write-ahead log) directly sets Patroni's failover reliability; co-locating it with a busy database host is common and is a confounder (section 6.2).
- **T3 [Needs verification].** `tc qdisc ... netem` adds delay, jitter, loss, duplication and reordering on an interface and needs the kernel module `sch_netem`; `iptables` or `nft` drops packets by address; the device-mapper targets `delay`, `flakey` and `error` put latency, intermittent errors or all errors under a block device; `echo b > /proc/sysrq-trigger` reboots immediately without sync and `o` powers off; `fallocate` fills a file system. They are used only on the Tier 1 rig. They are **not** run on the developer laptop (5.3), so whether the WSL2 kernel has them does not matter for the design.
- **T4 [Needs verification].** Jepsen is a Clojure framework with nemeses and checkers (Knossos for linearizability, Elle for transactional anomaly detection by cycle search in the dependency graph, with a "list-append" workload in which transactions append unique values to lists so that every anomaly leaves evidence); Porcupine is a Go linearizability checker (licence to be checked). The design takes the *method* (record invoke/complete events, unique values, check afterwards) from them and implements the small checker it needs in Go (section 13).
- **T5 [Needs verification].** Statistics: the "rule of three" says that after n runs with zero failures the 95 percent upper bound of the per-run failure probability is about 3/n. Used in 12.9 to say what a number of clean runs proves.
- **T6 [Needs verification].** Citus (the owner decided in `P17-B3` to include it, after the first campaign) is open source under AGPL-3.0 in its current releases and is built as a PostgreSQL extension; licence and the supported PostgreSQL majors are checked before it is installed on the rig.

## 4. The honesty rules

These are rules of the phase. Each has a mechanism in the tooling and a test (section 17); a rule without a mechanism is only a wish.

| # | Rule | Mechanism | Test |
|---|---|---|---|
| H1 | **No figure without the setup that produced it.** Every number that leaves the result store (in a document, the wiki, the changelog, a talk) carries: system, product version and commit, PostgreSQL major, rig id, workload id and script hash, data size, duration, repetitions, date. | `kingres-bench report` is the only way to produce a publishable table; it refuses to print a row whose run descriptor lacks one of those fields, and prints the line "setup: ..." under every table. | A descriptor with a missing field makes `report` exit non-zero. |
| H2 | **Every figure has its spread.** A figure is the median of n repetitions with the minimum and the maximum; a comparison says "A is faster" only when the ranges of A and B do not overlap and the difference exceeds **three times** the noise bound (H6, the same factor as 14.2); otherwise it says "no difference shown". | `compare` computes the verdict; the report prints the verdict text and not a bare ratio. | Unit tests with overlapping, touching and separate ranges. |
| H3 | **Date and version on every figure** (a figure ages: rigs drift, versions change). | The date is the start of the run, from the descriptor; the report prints it. | Part of the H1 test. |
| H4 | **The same settings on every system, or a stated reason.** Durability, TLS, memory, WAL and checkpoint settings are identical. | The **settings gate**: after setup the harness reads `pg_settings` of every instance of every system, diffs them against the common settings file, and refuses to start the run if a difference is not in the allowed list (ports, paths, `cluster_name`, the extension settings, the managed settings F5 that differ by construction, each listed with a reason). The gate reads `pg_settings` **and** `pg_db_role_setting` (the durability of a KingresDB database is set by `ALTER DATABASE ... SET synchronous_commit`, which `pg_settings` alone does not show, F5), compares the **list of preloaded libraries and the value of `compute_query_id`** (every system loads the same ones: `pg_stat_statements` is in the cluster's own preload list, F21, so S1 and S2 load it too), checks that replication and the coordination traffic are TLS on every system (F21), and checks `max_connections` against the clients of the run. The diff is stored in the run. | A deliberate difference (`work_mem`) stops the run. |
| H5 | **The client must not be the bottleneck.** A run is valid only if the client machine's CPU stays below 70 percent (all cores averaged, and no single pgbench thread above 90 percent) and the network is below half of its capacity. | The collector on the client machine samples `/proc/stat` and the NIC counters every second; `report` marks a run "client bound" and excludes its figures. | A synthetic run with a busy loop on the client is marked. |
| H6 | **Noise is measured, not assumed.** Every rig is qualified by an A/A test: the same system installed twice (or restarted from scratch), the same workload, interleaved. The spread found is the **noise bound** of that rig and **workload class** (read, write, analytic, load: a write workload on an SSD has a larger spread than a read one); a difference below three times the noise bound is not reported as a difference. | `kingres-bench aa` runs it; the bound is stored with the rig. A rig whose A/A spread of the W1 read workload on S1 is above 3 percent is not fit for publication until the cause is found; **a workload class with no A/A bound has no bound, and the report prints "no difference cannot be asserted: not qualified" instead of a verdict.** | A/A on the dev rig with a deliberate perturbation shows a larger bound. |
| H7 | **Defaults and tuned are separate figures, and tuning effort is equal.** The headline table of the performance workloads uses the product defaults of each system, with the common settings of H4; **the failover headline (W8, M1) is the exception: it is matched at the lowest documented settings, with the defaults printed beside it (decision `P17-F1`, 6.2)**. A tuned table lists every setting changed, and each system gets the same budget of changes. | Tuned runs use a separate settings file per system, listed in the descriptor; the report prints "tuned: ..." with the list. | Report test. |
| H8 | **Correctness before speed.** A performance figure counts only if the answers were right: result digests of the analytic queries equal across systems, row counts after loads equal, no unexpected errors, **and for write workloads every statement affects the rows it should** (8.0: the per-table `n_tup_upd` and `n_tup_ins` against the committed transactions). | Each query script stores a digest (`md5` of the ordered, rounded result) per run; `compare` fails the pair when digests differ; error counts are in the descriptor and shown. | A mutated query on one system is detected. |
| H9 | **No run of a campaign is dropped, and a campaign that is not published is still recorded** (decision `P17-P1`: the owner decides for each campaign whether it is published; the earlier rule "unfavourable results are published as well" is replaced). Invalid runs stay in the list with the reason (client bound, settings gate, crash); a published campaign is published whole, never as a selection of its figures. | The campaign file lists every run id; `report` prints the count of valid and invalid runs and the field `publication` (the owner's decision and its date); the work log entry of the campaign is made whatever the field says (14.4). | Report test. |
| H10 | **No TPC claim.** The words "TPC-C" and "TPC-H" never stand alone; they appear only as "in the shape of". | A check in `report` (a word list) fails on the bare words. | Unit test. |
| H11 | **The limits of the run are part of the result:** a mandatory paragraph (what the run does not show: one rig, one client, these sizes, this network). | `report` requires a non-empty `limits` field in the campaign file. | Report test. |
| H12 | **The baseline is configured as its own documentation recommends and is reviewed by an outside expert before the first publication.** A Patroni cluster misconfigured by the party that benefits from the comparison proves nothing. | The S2 configuration is kept in the repository with the page of the documentation of each setting; before the first publication it is reviewed by a named outside expert whom the owner chooses (decision `P17-P2`), and the review and the answers are kept with the campaign. | Process step in section 19 (step 12). |

## 5. The machines

### 5.1 What a fair comparison needs

1. **The same hardware for every system**: the systems run one after another on the same hosts, never at the same time, so that no system is helped by another's idle machines.
2. **A client machine of its own**, of the same class, on the same network segment, never one of the servers. Several clients if H5 says one is not enough.
3. **The same operating system image, kernel, file system and mount options** on every host, recorded; a dedicated block device (or a volume) for the data directory so that disk faults and disk measurements are possible.
4. **The same PostgreSQL major and the same compiler flags** for S1 and S2 as for the KingresDB package (section 6.1), and the same common settings (H4).
5. **Dedicated cores and memory.** No burstable or shared-core machine types, no other tenant that the rig's owner cannot see. On a cloud provider: instance types with dedicated vCPUs and local or provisioned-IOPS disks, one placement group (one zone, one switch), and the type name recorded.
6. **Stable clocks.** Time synchronisation (chrony) is on during performance runs and its offset is recorded; it is switched off only by the chaos clock nemesis and restored after.
7. **Warm-up** before every measurement, equal for all systems (section 8.0).
8. **Repetitions and spread** (H2): at least five repetitions for a published figure, three for an internal one, systems interleaved in a rotating order across repetitions so that a slow drift of the rig is spread over all systems.
9. **The description of the hardware is measured, not copied from a price list**: `kingres-bench describe` records the CPU model and count, memory, `lsblk`, the kernel, the sysctl values that matter, the transparent huge pages state, the governor, the NIC speed and the round trip time between the hosts, and the result of a short `fio` run on the data device (random 8 kB read and write, sequential read and write, queue depth 1 and 32). The numbers of the disk are what lets a reader see whether a result is disk bound.

### 5.2 The rig that gives figures worth publishing (decided: rented, B1 and B6)

**Decided (B1, B6).** Tier 1, the **qualified rig**, is **rented**, not borrowed or bought, within the spend ceiling of B6 (about 1,640 machine-hours, section 18). The provider and the machine type are not chosen yet and are not needed until the campaign is planned (21.1). The rig has this shape:

- **Four identical machines**: three servers and one client. Each at least 8 dedicated vCPUs (or physical cores), 32 GB of memory, a local NVMe or provisioned SSD of at least 400 GB for the data device (the larger-than-memory size of 8.0 is about 100 GB per server; on S4 each server also holds the standby of its neighbour, so 200 GB of data plus the WAL and the logs), a network of at least 10 Gbit/s between them, Ubuntu 24.04 (the platform of `setup-ubuntu.sh`), the same kernel.
- It runs S1 and S3 on one of the servers, S2 on the three servers (etcd co-located, with a variant of section 6.2), S4 on the three servers. That is the smallest rig on which every system of the roadmap exists and a failover has a majority.
- A scaling run (W9) needs more servers than three; it is a separate, optional **Tier 2** with up to six servers and one or two clients. A figure of W9 exists only if Tier 2 existed.
- With less than this (a rig of virtual machines on one host, or burstable machines) the figures are **internal**: they may be used to find bottlenecks and to compare two builds on the same rig, not to compare systems and not to publish absolute numbers. This is the line between publishable and not.

### 5.3 What the developer machine under WSL2 can and cannot do, and the safety contract

**Tier 0**, the **development rig**: one Windows machine with WSL2, no separate client, loopback networking, a virtual disk that lives on the C: drive. The C: drive of this machine has failed before when it filled up (the owner's recorded rule: check the free space on C: and in WSL, clean finished scratch areas, cap fuzzers; WSL fails when C: is full). **Safety of the machine comes before every other goal of Tier 0.** Anything that runs on it obeys the contract below; a fault or a load that cannot obey it does not run on Tier 0 at all (it runs on the Tier 1 rig or not at all).

**The contract (each rule has a mechanism in the tooling and a self-test, 17.1):**

1. **A hard disk budget that cannot be exceeded.** Everything a Tier 0 run writes (private installs, data directories, WAL, logs, per-transaction logs, the history, collector series, results before they are copied out) lives in one **size-limited file system** mounted at the harness root: a sparse file of a fixed size (**4 GiB**, which is both the default and the hard maximum, the owner's decision L1, set in `rig.env`; a larger budget needs a new decision of the owner) formatted once as ext4 and loop-mounted, and **reused by every run** (never re-created, never grown). The WSL virtual disk grows by at most that file's size, once, and never again for Tier 0; PostgreSQL that reaches the end of this file system stops (an error or a PANIC inside the file system) and cannot reach C:. If a loop mount is not available (**[Needs verification]** in the trial of step 3) the budget file system is a size-limited `tmpfs` (memory, at most a quarter of the memory of the WSL machine) and the budget is that smaller size; **an unbounded directory on the virtual disk is never used.**
2. **The run stops before the budget is reached.** A watcher inside the driver reads the free space of the budget file system and of C: (through `/mnt/c`) every 2 seconds. At 75 percent of the budget used it stops starting new work; at 85 percent it heals every fault, stops the load and the servers in order and marks the run `budget_stop`; the free space of C: below 40 GB at the start or below 25 GB during a run does the same. The history file is capped at 100 MB and the collector series at 50 MB at the source, and the run stops when either cap is reached.
3. **The budget is checked before the start, with every item counted**, not only "5 x the data": the sum over the instances of `max_wal_size` plus the replication slot cap plus a log allowance (20 MB), plus the data, the history, the pgbench logs, the installs and the tiny file system of rule 9. A run whose sum exceeds 70 percent of the budget (2.8 GiB of 4 GiB) refuses to start and prints the sum. With the Tier 0 file of rule 4 one instance counts at most 256 + 128 + 20 = 404 MB before data, so **four instances count about 1.6 GB before data and six instances about 2.4 GB**; with one private installation (about 0.4 GB, **[Needs verification]**: measured at step 3), the history and collector caps, the data caps of rule 5 and the tiny file system the four-instance cluster sums to about 2.5 GB (62 percent) and **the six-instance cluster of three groups is refused**. This is the cost of L1: **Tier 0 runs a cluster of three `kingresd` processes (so that a majority exists) and two groups, four instances** (group A: primary on server 1, standby on server 2; group B: primary on server 2, standby on server 3; the map group is group A), **[Needs verification]** that `clustertest` can place the groups so (step 3). The three-group cluster and every scenario that needs a third group run only on the rented rig.
4. **A Tier 0 settings file** (`pg-common-tier0.conf`) replaces the common file of 6.3 on this rig, and the settings gate accepts it **only** when the rig tier of the descriptor is `tier0` (the tier is part of the comparability key, so a Tier 0 figure can never be compared with a Tier 1 figure): `shared_buffers = 128MB`, `maintenance_work_mem = 64MB`, `max_wal_size = 256MB`, `min_wal_size = 64MB`, `max_slot_wal_keep_size = 128MB` (a slot that falls further behind is invalidated; it bounds the WAL a stopped standby or a move can pin), `max_connections = 100`, `max_prepared_transactions = 100`, `log_rotation_size = 10MB`. Whether `kingresd` lets these be set through its override mechanism (the managed list of F5 does not name `max_slot_wal_keep_size` or the rotation settings) is **[Needs verification]** at step 2; if it does not, the run does not start.
5. **Data caps** on Tier 0 (set for 4 GiB): pgbench scale at most 5 (about 75 MB), `kv` at most 200,000 rows, analytic tables at most 100 MB, at most three `kingresd` servers and four instances, one system at a time (S1b, S3 and S4 never run together), per-transaction logs only for runs of at most 60 seconds.
6. **Private copies only.** Every Tier 0 `install` takes a **private prefix under the harness root** (a `cp -a` of an existing installation of the major, with the extension installed in the copy), records it in the descriptor, and **refuses any prefix that does not carry the harness marker file**, in particular the shared installations of the developer's machine and anything outside the budget file system. PostgreSQL is not built from source on the laptop. S1 on Tier 0 is therefore the KingresDB build with no KingresDB extension preloaded (S1b of 6.1), labelled as such, and the configure flags of that build are copied into the descriptor.
7. **No change of the network of the WSL machine.** Nothing on Tier 0 runs `iptables`, `nft` or `tc` in the main network namespace, and nothing touches `lo`: they would affect every tool of the developer that uses loopback (the editor server, SSH, the port forwarding between Windows and WSL). Network faults on Tier 0 are only those of the fault hook (`Isolate`, `Partition`, F3), which cut `kingresd` calls and nothing else. A variant that puts the servers into a private network namespace with a virtual cable (`ip netns`) is allowed **only if** the trial of step 3 shows that it works and that removing the namespace restores everything; until then it does not run.
8. **No host-wide faults.** The following nemeses never run on Tier 0: `sysrq` power-off, `date -s`, `dmsetup` targets, `tc`, global `iptables`, a hypervisor suspend, and `kill -STOP` or `kill -KILL` of any process that the harness did not start (a pause or a kill acts only on a process whose id **and start time** were recorded by the harness when it started the process).
9. **The full-disk nemesis on Tier 0** runs only on a **second, tiny size-limited file system** (128 MB, a file inside the budget file system loop-mounted, or tmpfs by the harness; counted in the sum of rule 3) that holds the data directory of the one target instance, so that the budget file system and C: are never filled; it is skipped when such a mount is not available.
10. **Destructive scripts refuse by default.** `reset`, `clean`, the nemesis scripts and every `rm -rf` act only below the harness root and only when the root carries the marker file the harness wrote; `clean` is a **dry run unless `--yes` is given** and prints what it would remove; on a host that is not listed in `rig.env` and has no marker written by `prepare-host.sh`, the Tier 1 scripts (`sysrq`, `date`, `dmsetup`, `fallocate`, `iptables`) exit before doing anything.
11. **The lease watchdog is present.** A chaos run on Tier 0 starts only if `kingres-watchdog` is found next to `kingresd` or in the PostgreSQL program directory and `-allow-no-watchdog` is absent (F19); the descriptor records it. A run that had to use the flag is labelled `no_fencing`, and its results for N2 and N9 are **not findings** (a primary that lost its lease and was not stopped is then the expected outcome).
12. **Chaos on the laptop is allowed, within the 4 GiB budget (decision `P17-L1`).** It runs only what rules 1 to 11 let run; a scenario that needs more (a third group, larger data) is skipped and listed as "not covered on Tier 0", so that the campaign file says what the laptop did not do. The self-test (17.4) always runs.

It **can**:

- develop and test the harness, the scripts, the checker and the statistics (everything of section 17);
- run S1b, S3 and a three-server, two-group S4 as `clustertest` does (F2) at the data caps, to prove that every workload script runs and that its answers equal across systems (H8);
- run the **correctness chaos** with the nemeses that the contract allows (kills and pauses of harness-owned processes, the hook's `Isolate`, `Partition` and clock offset, a bucket move at a chosen phase) with the history checker, within the 4 GiB budget (L1) on the cluster of rule 3. A violation of C1 to C5 on a run with the watchdog present is a finding on any hardware; the timings are not valid;
- compare two builds on the same machine in an interleaved A/B (section 15) as a first filter, with the noise bound measured on that machine; the figures are **internal** and labelled "dev rig".

It **cannot**: give publishable absolute numbers, a comparison between systems, a scaling curve, or a result about disk or network behaviour (no network latency, one disk, the CPU shared with Windows); and it does not run the nemeses that the contract excludes (network faults beyond the hook, slow or erroring disk, power loss, clock steps of the host). Where a fault is not available the nemesis reports "not available on this rig" and the run records that this fault class was not covered.

**What 4 GiB cannot show (the cost of L1).** Beyond the limits above: the chained standby layout of three groups (the third group, and a failure of one server that holds a primary of one group and the standby of another, with three groups around it), a bucket move between three groups, a map group switchover with a third group present, data large enough to make a move or a catch-up last long enough for a fault at a chosen second of it, a slot or WAL pile-up that the 128 MB slot cap would invalidate before it shows, and anything that depends on the size of data. Those scenarios are run on the rented rig, and a Tier 0 pass says nothing about them.

## 6. The systems under test

### 6.1 One source, one set of flags

S1 and S2 run **PostgreSQL 18.7 built from the same source tree as KingresDB** (the repository at its upstream base, or the upstream tarball of the same version with its published checksum, **[Needs verification]** which of the two is available on the rig without network access to the repository) with **the same `configure` options and compiler flags as the KingresDB package** (**[Needs verification]**: read from `kingres/packaging/build` and `docs/design/build-options-phase16.md` when the rig script is written). A distribution's PostgreSQL package differs in flags (assertions, LLVM/JIT, ICU, compiler) and would measure the packaging, not the product. A variant with the distribution package is an optional extra row, labelled as such.

S3 and S4 use **the release package of KingresDB under test** (`.deb`), installed as a user would install it. A build with assertions (`cassert`) is never measured: the TAP suites use it and its timings are not representative (F1 notes it for `perf.sh`); the harness checks `SHOW debug_assertions = off` on every instance.

An additional system, **S1b**: the KingresDB binaries with none of the KingresDB extensions in `shared_preload_libraries`, on a plain instance. Compared with S1 it isolates the cost of the core patches of the fork (the register is `docs/dev/core-patches.md`, **[Needs verification]** that the patches can be isolated this way). Compared with S3 it isolates the extensions. It costs one extra install and a few runs, and it answers a question the roadmap does not ask but a reader will.

### 6.2 The four systems

| Id | What runs | Hosts | Clients connect to | Durability set (equal across systems) |
|---|---|---|---|---|
| S1 | One PostgreSQL 18.7 instance, TLS 1.3, SCRAM, `wal_level = logical` | one server host | its port | `synchronous_commit = on`, `fsync = on`, no standby (single node) |
| S2 | Patroni with etcd. **S2-2c**: one primary and **one** synchronous standby (two copies, as S4 with replica count 1); the third host runs etcd and nothing else. **S2-3h**: one primary and two standbys on the three hosts (the same three hosts as S4) | three server hosts | libpq `host=h1,h2,h3 target_session_attrs=read-write`, no proxy | `synchronous_mode: true`, `synchronous_node_count: 1`; `synchronous_commit = on`; after the failover the same; **TLS 1.3 and SCRAM on the clients, on streaming replication (`sslmode=verify-full` in `primary_conninfo`, as `kingresd` renders it, F21) and on the Patroni REST and etcd traffic**, so that the baseline pays what the product always pays. S2 is run through the workloads and, for faults, only through W8 (12.1, decision `P17-C-c`) |
| S3 | One KingresDB server: `kingresd` and one shard group, extensions loaded, the tables distributed with the default 128 buckets (so routing overhead is present) | one server host | the instance port, and, as a variant, the client entry point of `kingresd` (F12) | database durability `sync` (it equals `synchronous_commit = on`, F5; with no standby it is a local flush, as S1's `on`); `async` is `local` and is a labelled variant |
| S4 | A KingresDB cluster of three servers: three shard groups, each with one synchronous standby on a neighbour (the chained rule of the HA design, replica count 1), the map group on the first | three server hosts | `host=h1,h2,h3 load_balance_hosts=random` (P5), or the client entry point of each server | database durability `sync`; `defaultReplicaCount` 1 |

Notes on fairness, which belong in the report of every campaign:

- **Copies.** S4 with replica count 1 keeps two copies of each row; S2-2c keeps two; S2-3h keeps three. The headline comparison is S2-2c against S4 (same number of copies, same hosts); S2-3h is shown next to it because it uses all three hosts for copies.
- **Where the writes go.** S2 sends every write to one primary; S4 spreads them over three. That is the point of a sharded system and the result is what it is; S1 and S2 are the floor for workloads that fit one primary.
- **etcd placement.** Co-located etcd (on the database hosts, its data on the same device class) is what small Patroni clusters usually do and is a confounder (T2). Tier 1 runs it co-located with etcd's data on a separate small device if the rig has one, and records it. A variant with three dedicated small machines belongs to Tier 2.
- **Failover timers (decision `P17-F1`).** The headline figure of W8 and of the chaos timing is **matched at the lowest documented settings**: each product is set to detect a failure as fast as its own documentation allows it as safe. For S4 that is the minimum `timeoutSeconds` of 30 with a `failure-timeout` that does not raise the effective timeout `max(timeoutSeconds, 3 x failure-timeout)` above it (F4); for S2 the lowest `ttl`, `loop_wait` and `retry_timeout` that the pinned Patroni version documents as consistent with each other (T1, **[Needs verification]** from its documentation when the rig is built). Every value is stated with the page of the documentation that allows it. A second table beside it gives the **defaults** of each product, also with every setting stated; neither table is printed without the other. The cost: the headline shows the mechanism, not what a typical user gets, so a user on defaults must read the second table to see their own case. A result is never worded as "one mechanism is faster in itself".
- **Automatic failover of S4 is switched on** for W8 and for chaos (it is off by default, F4); the descriptor records its settings.
- **TLS and authentication.** F5 means every KingresDB instance is TLS 1.3 and SCRAM; S1 and S2 are configured the same, with `sslmode=require` on the clients, otherwise the baseline would not pay a cost that the product always pays.
- **Citus (S5), decided in `P17-B3`: yes, after the first campaign.** Citus is added once the figures for S1, S2, S3 and S4 exist (a second campaign, build step 10b), for the transactional, join and analytic workloads only (W2a to W6). It is installed from its own packages after its licence and its supported majors are checked (T6), configured with the same common settings, and it is **not** run through W7 (a different rebalancing mechanism) or through the chaos nemeses of section 12. Its configuration is kept in the repository with the documentation page of each setting, like S2's. The cost: extra installation and review work and rig time that the ceiling of B6 does not include (18), and a result that may not favour KingresDB, which goes to the owner under P1 like any other.

### 6.3 The common settings file

`kingres/bench/systems/pg-common.conf` is the file every system is configured from; it is part of the run descriptor and its hash is part of the comparability key (14.3). **Provisional until the rig is qualified**; the values below are the starting point, scaled to the memory of the hosts (the numbers are for 32 GB).

| Setting | Value | Why |
|---|---|---|
| `shared_buffers` | 8GB (25 percent) | the usual starting value; recorded; **the same on S4's instances**, where `kingresd` derives it from its memory quota (F5), so the quota is set such that the derived value equals this one and the gate checks it |
| `effective_cache_size` | 24GB | the planner's estimate of cache |
| `work_mem` | 64MB | analytic queries; same everywhere |
| `maintenance_work_mem` | 1GB | loads and index builds |
| `max_connections` | 500 | one value; `max_prepared_transactions` 500 on every system (the extension needs it, F6); the gate checks the clients of a run against it (on S4 each node holds its own clients plus the sessions forwarded by the others; the first-campaign ladder tops at 128 clients) |
| `shared_preload_libraries`, `compute_query_id` | the same set on every system, including `pg_stat_statements` | F21: the cluster loads it on every instance; the extension libraries `kingres_*` differ by construction and are listed in the gate with the reason |
| `wal_level` | logical | `kingresd` forces it (F5) |
| `max_wal_size` / `min_wal_size` | 32GB / 8GB | checkpoints are driven by the timeout, not the size (Tier 0 has its own file, 5.3) |
| `checkpoint_timeout` / `checkpoint_completion_target` | **5min** / 0.9 | short enough that every write window holds at least two timed checkpoints (8.0); with 15 minutes the first draft's windows ended before the first checkpoint, which flatters every system and hides the cost of full-page images that separates replicated setups |
| `fsync`, `full_page_writes`, `synchronous_commit` | on, on, on | never `fsync = off` for a published figure (F1 shows `perf.sh` does it) |
| `wal_compression` | off | |
| `jit` | off | a run that wants JIT is a variant |
| `huge_pages` | try | the state of the transparent huge pages is recorded and equal on every host (T-level recommendation of phase 20 is not known, **[Needs verification]** in its task 21) |
| `track_io_timing` | on | for the collectors |
| `ssl`, `ssl_min_protocol_version`, `password_encryption` | on, TLSv1.3, scram-sha-256 | F5 |
| `autovacuum` | on, defaults | write workloads need it |

KingresDB applies these through the override mechanism and the settings push of phase 13 (`Extra` of the rendering, `render.go`); S1 and S2 apply them in their configuration. The gate H4 proves that they landed.

### 6.4 Installation by script, reproducibly

All installation is done by idempotent shell scripts over SSH, run from the client machine. There is no configuration-management tool (it would add a runtime to the rig and a second thing to pin); the scripts are short, and each prints what it did.

- `kingres/bench/rig/` : `rig.env` (the host list and the roles of one rig: names, addresses, data device), `prepare-host.sh` (packages, users, the sysctl file, mount of the data device, `chrony`, `sysstat`, `fio`; the same on every host), `describe.sh` (section 5.1 point 9).
- `kingres/bench/systems/s1-postgres.sh`, `s2-patroni.sh`, `s3-kingres-single.sh`, `s4-kingres-cluster.sh`, `s5-citus.sh` (only if decided), each with `install`, `start`, `stop`, `reset` (return to an empty state), `status`. S4's `install` installs the `.deb` on every host and forms the cluster through the REST API as the `clustertest` helpers do (`InitCluster`, `JoinFrom`, F2) or through `kingres-cli` where a command exists (**[Needs verification]** which commands exist; the REST contract is the fallback).
- `kingres/bench/systems/versions.lock`: the exact versions and checksums of everything that is not ours: Patroni (installed into a virtual environment from pinned requirements with hashes), etcd (a release binary with its SHA-256), `fio`, `sysstat`, the PostgreSQL source tarball, and Citus if decided. A run records the lock file's hash. Versions are **chosen when the rig is built** (the pins are not known now; T1 and T2 are the reason).
- The pgbench of the client machine is built from the same source as S1 with the same flags and is the only load generator used (decision `P17-B2`: no other benchmark program; `fio` and `sysstat` only describe the hardware, they never compare databases). The cost: the order-entry workload W2b is less complete than a full TPC-C.

## 7. The harness

### 7.1 Layout

```
kingres/bench/
  README.md                  what it is, how to run a smoke run, where the results are
  rig/                       rig.env.example, prepare-host.sh, describe.sh, clean.sh
  systems/                   s1..s5 scripts, pg-common.conf, patroni.yml.tmpl, versions.lock
  workloads/                 one directory per workload id (w01-single-key ... w13-sketch-timepart)
    common/                  shared SQL: schemas, generators, the shapes of phase 12 are used from
                             contrib/kingres_columnar/perf/shapes.sql by path, not copied
  collectors/                sample.sh (client and servers: /proc, iostat, pg_stat_*), wal.sh, slot.sh
  chaos/                     nemesis scripts for the real rig (iptables, tc, dmsetup, sysrq, clock)
  results/                   <date>-<kind>-<rig>-<n>/ : run.json, summary.json, summary.md, SHA256SUMS
  campaigns/                 one file per campaign: the list of runs, the limits paragraph
kingres/control-plane/internal/bench/      Go: descriptor, statistics, compare, report, gate, schema
kingres/control-plane/internal/chaos/      Go: history, checker, schedule generator, nemesis interface, in-process nemesis
kingres/control-plane/cmd/kingres-bench/   the driver (not packaged)
```

The Go code is in the existing module so that it can use the helpers of `internal/clustertest` for the in-process rig (Go's `internal` rule); the shell parts have no Go dependency. `kingres-bench` is **not** in the `.deb`, the container image or the release archives (it is built by `go build ./cmd/kingres-bench` on the machine that uses it); **[Needs verification]** that `build-deb.sh` lists binaries explicitly and does not glob `cmd/*`. `kingres/docs/dev/repository-layout.md` gets the new directories when the first one is created (its own rule).

The driver's commands: `describe`, `gate` (settings and client checks), `run` (one workload on one system), `campaign` (a file of runs, interleaved), `aa`, `compare`, `report`, `selftest`, `clean`; and for chaos `chaos run`, `chaos replay`, `chaos check`.

### 7.2 The run descriptor (`run.json`)

Written at the start of a run and completed at its end; the run is invalid without every field.

- identity: run id, kind (performance, move, chaos, aa), campaign id, start and end times (UTC), the operator;
- product: KingresDB version, commit, package file name and SHA-256, PostgreSQL major and minor, `pg_config` flags, `debug_assertions` value;
- the system: id (S1 to S5), topology (hosts and their roles), the Patroni and etcd versions and configuration hashes, the cluster settings that `kingresd` holds;
- the rig: id, the output of `describe` (hardware, kernel, sysctl, THP, governor, NIC, RTT, `fio` figures), the clock state;
- settings: the hash and the content of `pg-common.conf`, the **diff of the effective `pg_settings` of every instance** (H4), the list of tuned settings if any;
- the workload: id, script hashes, the exact command lines, the data size in rows and in bytes per server, the seed, the warm-up and the measured duration, the number of clients and threads, the rate if any, the pgbench mode (`simple` or `prepared`);
- results: per repetition the throughput, the failure counts by class (from `--failures-detailed`), the latency percentiles, the digests (H8), the collector files, the client bound flag (H5);
- `limits`: what this run does not show.

### 7.3 Phases of a run

1. **Provision**: `reset`, then `install`/`start` of the system, the settings gate (H4).
2. **Load**: the schema and data of the workload by its own script, with the seed; the loader's duration and WAL bytes are recorded (they are W6 figures too); `ANALYZE`; `CHECKPOINT` on every instance.
3. **Warm-up**, equal on every system: for the in-memory size, `pg_prewarm` of every table and index on every instance (P3) followed by two minutes of the workload that are not recorded; for the larger-than-memory size, ten minutes of the workload (the cache reaches its steady state). Cold-cache workloads (W11) instead call `pg_buffercache_evict_all()` on every instance and drop the operating system caches.
4. **Measure**: the workload for the stated duration with the collectors running on all hosts.
5. **Collect**: pull the collector files and the per-transaction logs, compute the figures, hash everything, write `summary.json`.
6. **Between repetitions**: for write workloads on the in-memory size, a fresh load (so that bloat and the checkpoint state are the same in every repetition); for read-only workloads, a `CHECKPOINT` only.

Repetitions are interleaved by `campaign`: for systems A, B, C and repetition r the order is a rotation, never always the same system first.

### 7.4 Collectors

Plain, low-overhead, started by the driver over SSH; their cost is measured once (A/A with and without) and stated.

- On every host once a second: `/proc/stat`, `/proc/meminfo`, `/proc/diskstats` (or `iostat -x`), the NIC counters, the `df` of the data device and of the WAL directory.
- On every instance once a second through a metrics connection: `pg_stat_wal` (WAL bytes, records, full page images), `pg_stat_bgwriter`/`pg_stat_checkpointer`, `pg_stat_database`, `pg_stat_replication` (lag), `pg_replication_slots` (P1), a sample of `pg_stat_activity` wait events, and `kingres.bucket_move` while a move runs. The collector connection is a normal session with a low `statement_timeout` and is counted in the cost.
- On the client: pgbench progress lines every 10 seconds (`-P 10`) and the per-transaction log (`-l --log-prefix`), with `--sampling-rate` chosen so that the log stays below 2 GB (full log when the rate is below about 5000 transactions per second). The sampling rate is recorded; percentiles above p99.9 are only reported from full logs.
- `kingresd` itself: `/metrics` (the control plane's Prometheus endpoint; no store is bundled) scraped once a second with the metrics token. The CPU and memory of the `kingresd` process come from `/proc`, which is how the cost of the control plane to the foreground load is seen.

## 8. Workloads W1 to W13

### 8.0 Rules common to all

- **Two sizes, defined against RAM, and stated per server and in total** (decision `P17-B4`: **two sizes for the main workloads W1, W2a, W2b, W5 and W6; W3, W4 and W7 to W13 run at *fits* only, and W11 keeps the two scales of its own definition**; the cost is about 70 of the 250 rig-hours of the first campaign and 400 GB of disk per server; this also fixes a mix of "memory" and `shared_buffers` in the first draft). **fits**: the data of **one server** is at most half of `shared_buffers` (4 GB on the 32 GB hosts), so after the load it is all in memory. **spills**: the data of one server is at least three times its RAM (about 100 GB per server on 32 GB hosts). Every table of results prints **the total data and the data per server** and the regime of each system.
- **Two ways to compare a scaled-out system with a single server, both reported.** (a) **Equal data per server**: S1, S2 and S3 hold the data of one server, S4 holds three times as much in total (each of its servers holds the same as S1): the regime is the same everywhere, and the ratio is the cost or gain of routing and coordination. (b) **Equal total data**: S4's three servers hold what S1 holds alone: the data per server is a third, which may move S4 into another caching regime; this is the honest scale-out view and the report says that the ratio mixes the cache effect with the cost of the system. The headline table is (a); (b) is run for W1 and W2a and printed next to it.
- **Load shape.** Each workload is run (a) **closed loop** with the clients stepped (first campaign: 4, 32 and 128; the full ladder 1, 4, 16, 64, 128, 256 for W1 and W2a only, later) to find the knee and the maximum, and (b) **open loop** at fixed rates of 50 and 80 percent of the **lowest closed-loop maximum of the systems in the comparison set** at that size (not of S1 alone: a synchronously replicated system can saturate below 80 percent of an unreplicated single server, and its latency at a rate above its maximum is not comparable), the same absolute rates on every system; a replicated single-node S1 (with a synchronous standby) is added to the set for choosing the rates. Closed-loop figures answer "how much"; open-loop percentiles answer "how long does a user wait" (P2).
- **Checkpoints must be inside every write measurement** (this corrects a flaw of the first draft, in which a 7 minute run ended before the first timed checkpoint). On every system `checkpoint_timeout` is **5 minutes** and `max_wal_size` is large enough that checkpoints are timed (6.3). For a workload that writes: warm-up 10 minutes, measured window **at least 12 minutes (at least two full checkpoint cycles after the first)**, 15 minutes for *spills*; the harness reads `pg_stat_checkpointer` (timed and requested counts, buffers written, write and sync time) and `pg_stat_wal` (`wal_bytes`, `wal_fpi`) on every instance at the start and the end of the window in one snapshot, prints them with the figure, and **rejects a write run whose window holds fewer than two timed checkpoints on any instance**. Read-only workloads: warm-up 2 minutes (fits) or 10 (spills), window 5 minutes (10 for spills). Tier 0 smoke runs use 30 seconds and are exempt (they are not figures).
- **Load once, step the ladder.** The load is made once per system-run and the ladder levels run back to back on the same loaded state; a write workload is reloaded between mixes and between repetitions (7.3).
- **Clients and threads.** `-j` is half the clients but at most the number of client cores minus two; H5 decides whether the client is enough. The gate checks the clients against `max_connections` (for S4 it counts clients x 2, because each node holds its own clients plus the sessions forwarded by the others).
- **Prepared and simple.** The first campaign runs `-M prepared`; `-M simple` is run for W1 and W2a on S4 and S1 only, to see whether routing penalises one of them (**[Needs verification]** by the first S4 run).
- **Failures are counted and shown.** pgbench aborts a client on an error that is not a serialization failure or a deadlock (F16), so **pgbench cannot run a failover test at all** (it ends at the first lost connection). The router reloads its map and repeats a statement that met `KS001` "when it can" (F7); when it cannot, the client sees the error. The count by class (`--failures-detailed`) is part of every performance result. **W8 and every chaos workload are run by the Go driver** (reconnecting clients, an open-loop issue schedule, per-second counts), not by pgbench (12.2); its figures are comparable between S2 and S4 only with the same driver, timeouts and retry policy on both.
- **Rows affected are checked** (H8 extended to writes). A write script is valid only if every statement affects the rows it is meant to: in a smoke run of every write workload on every system the harness compares, per table, the delta of `n_tup_upd` and `n_tup_ins` (summed over the instances of a system) with the number of committed transactions times the expected rows per transaction; a mismatch invalidates the workload on that system. (The first draft of W2a updated no teller row in most transactions; this check would have caught it.)
- **Verification of the path.** Workloads that must use a given path (W4, W5) first run `EXPLAIN` and assert the name of the node that proves the path; a plan that has changed path invalidates the run.

### 8.1 The table of workloads

Priority: **P1** is the core of the first campaign, **P2** the rest. `fits` rows are for 32 GB hosts and are per server unless said.

| Id | Priority | Workload | Systems | Data | What is measured |
|---|---|---|---|---|---|
| W1 | P1 | Single-key reads and writes (kv) | S1, S1b, S2, S3, S4 | per server: fits 5M rows (about 0.8 GB incl. index); spills 500M rows (about 100 GB); S4 holds 3x in the equal-data-per-server comparison (8.0) | throughput, p50 p95 p99 p99.9, failure rate; the cost of routing is S3 and S4 against S1 and S1b |
| W2a | P1 | pgbench `tpcb-like` shape, **routed**: every statement carries the branch id | all | per server: fits scale 250 (about 3.75 GB); spills scale 6500 (about 100 GB); S4 holds 3x in the equal-data-per-server comparison (8.0) | throughput, latency, share of single-group transactions |
| W2b | P2 | Lite order-entry mix in the shape of TPC-C: new-order and payment, colocated tables and a reference table | all | fits: 50 warehouses per server; spills: 700 per server (a warehouse is of the order of 100 MB, general knowledge, to be measured) | throughput, latency, the cross-warehouse share |
| W3 | P1 | Transactions that write in several groups | S4 (and S3, S1 as 0 percent), S2 for the same logical mix | as W2a, *fits* only (B4) | throughput and latency against the share of remote rows: 0, 1, 5, 25, 100 percent; the cost of two-phase commit |
| W4 | P1 | Joins in each path of `kingres_shard` | S1, S3, S4 | fits: 20M order rows, 2M customers (*fits* only, B4) | time of one query alone and at 8 clients, per path; the cost of the complete scan with the pushdown switches off (ADR 0022) |
| W5 | P1 | Aggregation, order and limit over all groups in the shape of TPC-H | S1, S3, S4, S2 | fits: 6M line rows; spills: 600M | elapsed time per query, throughput of 4 concurrent streams, rows moved |
| W6 | P1 | Bulk load: `COPY`, multi-row `INSERT`, `INSERT ... SELECT` | all | 50M rows of the kv shape (fits), 1G rows (spills) | rows per second, the WAL bytes per row, the time to the first query |
| W7 | P1 | Bucket moves and a rebalance under load | S4 (and a 4th server) | see section 10 | see section 10 |
| W8 | P1 | A workload through a failover, **run by the Go driver** (not pgbench, 8.0), faults of each mechanism of 12.3 (server power off and isolation for **A**, an instance kill with `kingresd` alive for **L**, `kingresd` kill for **F**) | S2-2c, S2-3h, S4 | W1 write mix at 50 percent of the lowest maximum | time to recover **per mechanism**, writes lost, errors seen, with the detection settings printed (section 12); the headline is at matched detection settings with the defaults beside it (F1); S2 is run through this workload only (C-c) |
| W9 | P2 | Scaling from 1 to N servers | S3 (N=1), S4 (Tier 2) | fixed data per server and fixed total data | throughput against servers, where it stops |
| W10 | P2 | The write cost of the ledger | S1, S3, S4 | as W1 and W2a | throughput, latency, WAL bytes per transaction, block building lag, `ledger_verify` time, size overhead |
| W11 | P2 | Columnar against row storage in isolation | S1 (heap), S3, S4 | shapes of `shapes.sql`, scale 1 and 10 | section 11 |
| W12 | P2 | Hybrid: writes into recent partitions while analytics read old ones | S3, S4 | a time-partitioned fact table | section 11 |
| W13 | P2 | `kingres_sketch` accuracy and speed; `kingres_timepart` policy run | S3, S4 | | section 11 |

### 8.2 The exact commands

All run on the client machine. `$HOSTS` is the system's host list (one host for S1 and S3, three for S2 and S4); `$C` the clients, `$J` the threads, `$T` the seconds, `$R` the rate. The connection string always has `sslmode=require` (F5).

**W1** (`workloads/w01-single-key/`). Schema (S1, S2, S3, S4 identical; S3 and S4 then distribute):

```sql
CREATE TABLE kv (id bigint PRIMARY KEY, v bigint NOT NULL, pad text NOT NULL);
-- S3 and S4 only, on the map group primary:
SELECT kingres.create_distributed_table('kv', 'id');
```

Load: `INSERT INTO kv SELECT g, 0, repeat('x', 100) FROM generate_series(1, :rows) g` through the path the system supports (a server-side generation on S1 and S2; on S3 and S4 the load is W6's `COPY` so that the router distributes, and the row count is checked). Scripts:

```
-- w1_read.sql
\set id random(1, :rows)
SELECT v FROM kv WHERE id = :id;
-- w1_write.sql
\set id random(1, :rows)
UPDATE kv SET v = v + 1 WHERE id = :id;
```

Commands (closed loop and open loop):

```
pgbench -n -M prepared -c $C -j $J -T $T -P 10 -D rows=$ROWS \
  -f w1_read.sql@9 -f w1_write.sql@1 \
  -l --log-prefix=$OUT/w1 --failures-detailed "$CONNSTR"
pgbench ... -R $R ...            # open loop: the same, with a rate
```

Mixes: 100/0, 90/10 and 0/100 read/write. Metrics: transactions per second, latency percentiles from the log, failures by class. Record: `$OUT/w1.*` logs, the progress file, collector files.

**W2a**. pgbench's own `tpcb-like` shape, with the distribution column `bid` in every statement so that every transaction goes to one group. In the pgbench tables an account belongs to branch `(aid-1)/100000+1` and a teller to branch `(tid-1)/10+1`, so the script draws the **branch first and derives the account and the teller from it**; the first draft drew `tid` independently of `bid`, and its teller `UPDATE` then matched no row in most transactions (a transaction that did a quarter less work on every system, and S4's single-group claim true only because the work was skipped). The "rows affected" check of 8.0 guards this:

```
\set bid random(1, :scale)
\set aid (:bid - 1) * 100000 + random(1, 100000)
\set tid (:bid - 1) * 10 + random(1, 10)
\set delta random(-5000, 5000)
BEGIN;
UPDATE pgbench_accounts SET abalance = abalance + :delta WHERE aid = :aid AND bid = :bid;
SELECT abalance FROM pgbench_accounts WHERE aid = :aid AND bid = :bid;
UPDATE pgbench_tellers SET tbalance = tbalance + :delta WHERE tid = :tid AND bid = :bid;
UPDATE pgbench_branches SET bbalance = bbalance + :delta WHERE bid = :bid;
INSERT INTO pgbench_history (tid, bid, aid, delta, mtime) VALUES (:tid, :bid, :aid, :delta, CURRENT_TIMESTAMP);
END;
```

The tables are created with `pgbench -i -I dt`; the keys are created by the harness as `(bid, aid)`, `(bid, tid)`, `(bid)` (a primary key of a table distributed by `bid` has to contain it, **[Needs verification]** against the README's rules for keys; pgbench's own `-I p` creates `(aid)`); the four tables are distributed by `bid` (colocated, `colocate_with`); the data is loaded with `pgbench -i -I g` (client side generation, which goes through the router as `COPY`; **[Needs verification]** that the generation step of pgbench works against a distributed `pgbench_accounts` in this tree; fallback: the W6 loader). The unrouted built-in `tpcb-like` is also run on S1 and S2 for reference and is **not** run on S4 as a headline (its `aid` statements cannot be routed by `bid`: a result that would measure the complete scan; it can be run as a labelled "unrouted" row, which is itself a finding). Command: `pgbench -n -M prepared -c $C -j $J -T $T -P 10 -s $SCALE -f w2a_routed.sql -l --log-prefix=$OUT/w2a --failures-detailed "$CONNSTR"`.

**W2b** (lite order-entry mix). Tables `warehouse`, `district`, `customer`, `stock`, `orders`, `order_line` distributed by warehouse id and colocated; `item` a reference table. Two transaction scripts, new-order (ten order lines, one percent of the lines supplied from another warehouse) and payment (fifteen percent of the customers belong to another warehouse), in the proportions 45 to 43 of the standard mix (general knowledge of the TPC-C mix, used only as a shape). The scripts are written with `\set` and `\gset` of pgbench and are new work of the build order (step 8). Delivery, order status and stock level are added later; stock level is the scatter query. Metrics as W2a plus the share of transactions that touched two groups (counted from the log of the extension's router; **[Needs verification]** what the extension exposes: `pg_stat_statements` or a counter; otherwise the share is computed by the script from the data it chose).

**W3**. W2a with a parameter `p` (percent) of transactions in which the account belongs to another group than the branch and teller:

```
\set pick random(1, 100)
\set aid_home random(1, 100000 * :scale)
-- remote: pick the account from the list of another group's branches
SELECT bid AS rbid FROM bid_pick WHERE grp <> :homegrp AND n = :rn \gset
```

`bid_pick(n, bid, grp)` is a reference table on S3 and S4 and a plain table on S1 and S2 (so the extra read costs the same on every system), filled from the placement of the buckets read from the catalog after the load (`kingres.bucket_for` and the placement of the colocation group); on S1 and S2 the `grp` column is `bid mod 3` so that the logical mix is the same. With `p = 0` the cost of the additional read is measured and subtracted in the report. The transaction then updates the account of another group and the branch of its own: two groups, two-phase commit. Percentages 0, 1, 5, 25, 100. The two-phase commit's window (prepared transactions, recovery) is observed through `check_cluster()` after each run (it must be empty). Metrics: throughput and latency against `p`; the same S2 run uses the same logical mix on its single primary (all in one place), which shows what the extra cost of S4 buys at each `p`.

**W4**. Tables `orders(id, customer_id, ...)` distributed by `customer_id`, `customer(id, ...)` distributed by `id` and colocated with `orders` for the colocated case, a reference table `region`, a second distribution for the repartitioned cases. One script per path, each starting with an `EXPLAIN` assertion (8.0):

| Script | Path (the names of the README) | Switch that forces the fallback for the same statement |
|---|---|---|
| `w4_colocated.sql` | colocated join | `kingres_shard.enable_pushdown_closed = off` for a closed colocated join, `enable_pushdown_join = off` for one that is not closed (README: the first governs closed queries, the second a join that is not a closed query); both are listed and the `EXPLAIN` assertion tells which applies |
| `w4_reference.sql` | join with a reference table | `enable_pushdown_closed = off` or `enable_pushdown_join = off`, as above |
| `w4_repart_routed.sql` | repartitioned join, routed | `enable_repartition_join = off` |
| `w4_repart_broadcast.sql` | repartitioned join, broadcast (against `repartition_max_bytes`, default 64 MB; one size below and one above, the latter must fail with the documented error and is recorded as such) | same |
| `w4_scan.sql` | complete scan (a join no path handles) | `enable_pushdown = off` (everything falls back) |

Each script is run `-c 1` and `-c 8` for `-T 120` (*fits* only, B4), and again with its fallback switch set, to put the cost of the complete scan next to the faster path (it is the fallback of every query and stays, ADR 0022: the figure is the size of the gain of a path, and the candidate list of section 15). S1 runs the same statements as plain SQL; S2 equals S1 in plan and is not repeated unless the hosts differ. Digests (H8) of the ordered result compare S3, S4 with S1.

**W5**. Eight analytic statements in the shape of the TPC-H pricing summary (grouped aggregates over one big table), forecast revenue (filtered sum), shipping priority and a few others (joins with ordering and limit), written by the project and listed in `workloads/w05-analytics/`. Data comes from the project's own generator (`generate_series` with fixed distributions, seed), not from `dbgen`. Run: one statement at a time, one client, five repetitions after one unrecorded, with `psql -X -At -f` and `\timing`; then four concurrent streams of the eight statements in random order (`pgbench -c 4 -T 600 -f` of eight scripts). Settings that matter are the same on every system (`work_mem`, `jit`, `max_parallel_workers_per_gather`), and a second set of rows with `kingres_shard.enable_pushdown = off` measures the complete scan against the pushdown for each statement. Metrics: elapsed time, rows moved to the origin (from `EXPLAIN (ANALYZE)` of the fallback), digests.

**W6**. Bulk load of the kv shape:

```
psql "$CONNSTR" -c "\copy kv FROM 'part-00.csv' WITH (FORMAT csv)"      -- one stream
for i in 00..15: psql ... -c "\copy kv FROM 'part-$i.csv'" &             -- 16 streams
pgbench -n -c 8 -T 120 -f w6_multirow.sql ...                            -- multi-row INSERT of 1000 rows
psql -c "INSERT INTO kv2 SELECT ... FROM generate_series(...)"           -- server side, colocated INSERT ... SELECT (README step 5)
```

Files are generated on the client before the run and are not part of the time. Metrics: rows per second, elapsed, WAL bytes written by every instance (`pg_stat_wal` before and after, P1), CPU of each host. The same on S1 and S2 (S2 with its standby's apply lag recorded). On S3 and S4 the row router and the batch settings (`insert_batch_rows`, `insert_batch_bytes`, F-level defaults 1000 and 1 MB) are part of the descriptor.

**W7** and **W8**, **W11 to W13**: sections 10, 12 and 11.

**W9**. W1 mixed and W2a on S3 (one server) and on S4 with 2, 3, ..., N servers: (a) fixed data per server (the data grows with the cluster, the "weak" curve), (b) fixed total data (the "strong" curve). Adding a server uses the product's own flow (`add server`, then the rebalance of W7), so the cost of growing is measured on the way. The client count is raised with the cluster until H5 says the client is the limit, and a second client machine is then added. The result is a curve, drawn from medians with their ranges; the point where it flattens is the finding.

**W10**. The write mixes of W1 and W2a on tables put under ledger control (`kingres.ledger_enable`, the variants the README lists: append-only and updatable, **[Needs verification]** the exact function arguments and variants at build time), against the same tables without it, on S1 (the extension loaded in a plain instance if it can be) or S3 and on S4. Measured: transactions per second, p99, WAL bytes per transaction (from P1), the lag of block building (`ledger_status`), the CPU of the ledger background workers, and, for the publication that `kingresd` does, the CPU of `kingresd` and the size of the published log. `ledger_verify` is timed for 1, 10 and 100 million entries. The size overhead per row is read from `pg_total_relation_size` of the ledger tables. F14: the README quantifies none of this.

## 9. What phase 20 measures, and how the two phases share workloads

Phase 20 plans its measurements (its task 21, section 24) **before** phase 17, with the experiments E1 to E11 on a three-server cluster on dedicated hardware, "shared in spirit with phase 17 (which measures the cluster as a whole, after 0.3.0)" and "a small harness of SQL scripts and a driver in `kingres/test`".

**Order (decision `P17-T1`).** Phase 20 ships with 0.3.0 and phase 17 is the last of all phases, so **phase 20 makes its measurements first**, with a thin driver and the descriptor of 7.2 of its own, and this phase finds `kingres/bench/` already there and extends it. What phase 20 measures stays with phase 20 and is not repeated here. To avoid two harnesses and two sets of near-identical scripts:

1. **One place**: the SQL scripts and the pgbench scripts of phase 20 go into `kingres/bench/workloads/` under the id of the workload they instantiate; `kingres/test` is not created (F13: neither directory exists). The driver of phase 20 is the thin first version of `kingres-bench` (7.1) that phase 20 builds, since it comes first (T1), and that this phase extends. **This is a hand-off to the owner of phase 20's design, not an owner decision**: phase 20 creates the directory and updates `repository-layout.md`; step 1 of this phase's build order then extends it, after a check of what phase 20 left (**[Needs verification]** when this phase starts).
2. **The mapping**:

| Phase 20 experiment | Uses workload | What stays with phase 20 |
|---|---|---|
| E1 (cold and warm reads and scans, by table size 0.25x to 1x of the pool, heap and columnar, hash and reference) | W1 reads, W11 scans, with its own size ladder | the comparison **with** and **without** warm-up; phase 17 measures only the product with warm-up **off** |
| E2, E4, E5, E8 (read rate, `pg_buffercache` cost, staying warm, autoprewarm) | none of phase 17's | all of it |
| E3 (warm-up against a write load) | W2a write mix as the load | the warm-up part |
| E6 (the memory profiles) | W1, W5 as loads | the profiles; phase 17 runs with the profile `balanced` and records it in the descriptor |
| E7 (the delay a chunk causes to `ALTER TABLE`) | none | all of it |
| E10 (WAL directory move under write load) | W1 write mix as the load | the move of `pg_wal`; it is **not** a bucket move and not W7 |
| E11 (the memory calculator) | none | all of it |

3. **No figure is measured twice.** The warm-up, the profiles, the WAL directory and the memory calculator are phase 20's. The cluster comparison, the rebalance, the failover, the ledger, the columnar and the analytic workloads are phase 17's. Where phase 20 needs a number that phase 17 produces (the foreground load against which it measures), it takes the workload definition, not the figure.
4. **Warm-up is off in every phase 17 run** (it is off by default, ADR 0047's rule); the descriptor records its state. A phase 17 run with it on is a labelled variant and is the only overlap, and it uses phase 20's settings, not a copy.
5. **The same rig and the same descriptor**: phase 20's runs use the run descriptor of section 7.2 and the honesty rules of section 4, so the two phases' results can be compared in the same store. Phase 20 runs before phase 17's harness exists (T1), so its results are recorded in the descriptor format of 7.2 by its thin driver or by hand, and are migrated into the result store when this phase starts.
6. **Shared hardware time.** Phase 20 measures first, on the hardware its own design names; the rented rig of this phase is not shared with it in time.

## 10. Part 1b: the measurements of bucket moves (W7, task 3a)

### 10.1 Set-up

S4 of three servers with a fourth server joined and empty (the case of "add a server and rebalance"), replica count 1, database durability `sync`. A colocation group of the W2a tables plus `kv`, distributed with a **bucket count chosen so that one bucket (all partitions of the group in it) is** about 64 MB, 512 MB and 4 GB (`create_distributed_table(..., bucket_count)`; the sizes are read from the catalog after the load and recorded). Each size is a separate load.

### 10.2 What is measured, for one move

For each bucket size, and for each foreground load of: none; open-loop W1 write mix and W2a at 20, 50 and 80 percent of the maximum of S4; and writers that hit the moving bucket's keys against writers that do not (keys of the bucket are known from `kingres.bucket_for`; F7 says the switch lock stops **every** writer of the group's tables on the source, and this proves or refutes the README on a real load):

1. **The duration of each phase** (preparing, copying, catching up, switching, cleaning), from the moments `kingres.bucket_move.phase` changes (sampled every 50 ms by the collector; **[Needs verification]** whether the table or the move's task step records timestamps per phase; if yes they are used and the sampling is only a check).
2. **The WAL generated and the WAL shipped, kept apart** (the first draft summed `wal_bytes` over standbys, which generate almost none: `pg_stat_wal` counts only what an instance generates). **Generated**: `pg_stat_wal.wal_bytes` (and `wal_fpi`, the count of full-page images) of the source primary, the target primary and the map group primary, read before the move and after the cleaning **in one snapshot together with `pg_stat_checkpointer`** (a crash resets the statistics, so a run that includes a kill is not used for this figure). **Shipped to standbys**: for each standby the difference of `pg_last_wal_receive_lsn()` between the start and the end (its primary's WAL that it received), reported as its own column. **Only an idle run gives an absolute figure for a move**: under a foreground load the delta contains the foreground WAL, so for loaded runs the harness measures a **matched no-move interval of the same length just before** and reports the difference, and says that it is a difference of two noisy figures. Reported: the sum generated, the sum shipped, the sum **per byte of bucket data moved (the WAL amplification)**, the share of each phase (the collector reads the counters at each phase change), **and the same with and without full-page images** (the move's first touch of a page after a checkpoint writes an image: the amplification depends on where the checkpoint falls, so `checkpoints_timed` and `wal_fpi` across the move are printed, and the idle runs are repeated at a fixed distance after a checkpoint). The source's decoding does not itself write WAL; the target writes the copy, the catch-up and the subscription bookkeeping; the cleaning writes the drops; the measurement shows the real numbers instead of this argument.
3. **The WAL retained** by the logical slot on the source while the move runs: `pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)` once a second, its maximum and the time above 1 GiB (compare `SlotWarnBytes` of F4 for a physical slot; the logical slot of a move is in `pg_replication_slots` with `wal_status`, which is recorded so that a `wal_status = extended` or worse is seen).
4. **The peak disk use** on the source and on the target: `df` of the data device and `du` of `pg_wal`, once a second; including the orphan tables of the source that live until `move_cleanup_delay` (so the source does not free the space at the end of the move: the time to free is measured).
5. **The wait of writers at the switch, on the source and on the target** (both nodes are locked, F7): from the per-transaction logs, the latency of the transactions that overlap the switching interval against the others, for writers on each node; the distribution (p50, p99, max) and the number of transactions affected; **how many switch attempts are abandoned and retried** (the detail of the move and the log lines of the extension, **[Needs verification]** the exact text; the counter `move_switch_attempts` bounds it). The table `kingres.bucket_move` has only `started_at`, `updated_at` and `finished_at` (F20), so the phase durations come from sampling the phase every 50 ms; this is required, not optional.
6. **The effect on the foreground load**: throughput and latency percentiles in 1-second buckets over the whole run, with the phases marked, so that the dip at the copy, the catch-up and the switch can be seen against the level before and after. Reported: the mean change in each phase and the worst second.
7. **Several moves at once** (extension level: N sessions each calling `kingres.move_bucket` for a different bucket, N = 1, 2, 4, 8, because the extension allows it and the control plane runs one at a time, F7): the same figures, plus the total time against N. First a measurement of the extension; whether the control plane should run more than one is a finding for Part 2.
8. **A move that is cancelled or fails and is undone**: `kingres.cancel_bucket_move` at 25, 50 and 90 percent of the copy; the target dying (a kill of the target instance, a fault of section 12) during copying. Measured: time to the state "undone", WAL generated by the undo, the orphan tables left and the time they live.
9. **A whole rebalance**: after the fourth server joins, the rebalance that the control plane plans and runs (one move at a time), on the data of each bucket size, with and without a foreground load: duration, number of moves, total WAL and total bytes moved across all instances (the amplification of the whole run), the foreground curve of item 6, the alerts raised, `kingresd`'s CPU. **There is no S2 counterpart**; this is stated in the result and is not hidden.

### 10.3 Statistics

Five repetitions per cell for the small and middle bucket sizes, three for 4 GB, each starting from a fresh load. The cells are many (3 sizes x 4 loads x item list), so the first campaign runs the table in a fixed order of priority: (idle, 64 MB), (idle, 512 MB), (50 percent write load, 512 MB), then the rest. The result of a cell is the median and the range of each figure; the WAL figures vary little between repetitions and the duration varies more, which the ranges show.

## 11. Part 1c: analytics, columnar, hybrid, sketch, time partitions (task 3b)

**W11, columnar against heap in isolation.** Reuse the shapes and the queries of `contrib/kingres_columnar/perf/perf.sh` and `shapes.sql` by path (the harness calls the same SQL; `perf.sh` stays as the developer's quick tool). What is added, because `perf.sh` does not do it (F1): the build is a release build and the server has `fsync = on` and the common settings (H4); **a cold and a warm cache** (P3); **serial and parallel** reads of the columnar table, with `max_parallel_workers_per_gather` 0, 2 and 4 and the extension's parallel scan (F17); scale 1 and 10 (the larger is above memory); every codec of `compression` (`none`, `pglz`, `lz4`, `zstd` at levels 3 and 9); narrow and wide projections; selective and unselective filters; and the **cases in which columnar is expected to lose**, measured and stated: a point lookup by key, a read of all columns, a small table. Reported per cell: size on disk (`pg_total_relation_size`), elapsed time of each query (median and range of five, one unrecorded), shared hit/read counts (`EXPLAIN (ANALYZE, BUFFERS)`), and the plan node. The hypothesis recorded in the roadmap is that the gain is from reading less and not from computing faster, and that for data in memory it may be small; **the run decides it**. Also on S4 for a hash-distributed columnar table (bucket moves carry the access method, F-level README "Columnar storage").

**Conversion cost.** Converting a partition to columnar storage (`begin_leaf_conversion` and the flow of the time partitions): time, WAL bytes, the wait of the writers of the partition, and the peak disk use, for partitions of 1, 10 and 100 GB; with and without a writer load into the neighbouring partitions.

**W12, the hybrid workload.** A time-partitioned fact table (`kingres_timepart` policy, daily partitions): writers insert at a fixed open-loop rate into the current and the previous partition (a pgbench script of a multi-row insert with `now()`-based timestamps), while analytic statements run on the old partitions: a grouped aggregation over a time range, a few columns of a wide table, a selective filter, each with a statement of its own. Four arms: old partitions in **heap** or **columnar**, with the analytic load **off** or **on**. Reported: the write throughput and latency percentiles with and without the analytic load; the analytic query times with and without the write load; on S3 and on S4. The write rate is 50 percent of the maximum of W1's write mix on the same system so that neither side is saturated by design.

**W13, sketch and time partitions.** `kingres_sketch`: the accuracy (relative error of the approximate distinct count against the exact count over 1 million to 1 billion distinct values and the error rate asked, `count_distinct_error_rate`) and the time of the approximate against the exact one, on one server and pushed to the groups (`count_distinct_mode = approximate`). `kingres_timepart`: the cost of one policy run (partitions created and dropped, time, locks, WAL) at 100, 1000 and 10000 partitions.

**The rule for the result (decision `P17-B5`, decided).** Where a measurement shows no gain for a stated use, the documents say so. A feature keeps its place by a measured use. **Decided (B5):** the feature stays and is marked "not shown to help for this use" in its README and the guide, and is reviewed after each release; removal would be a new decision of the owner. The cost: no one loses a feature and the documents are honest, but the maintenance cost stays. No claim of benefit is added to a README or the guide without the run id that shows it (H1).

## 12. Part 3: chaos testing

### 12.1 Two rigs, one harness

| Rig | Where | Faults | Valid for |
|---|---|---|---|
| **In-process (Tier 0)** | one machine, three `kingresd` processes on loopback as `clustertest` makes them (F2), a driver in Go, **under the safety contract of 5.3** within the 4 GiB budget (decision `P17-L1`) | kills and pauses of processes the harness started, the hook (`Isolate`, `Partition`, clock offset, task and failover fault points, F3); nothing host-wide | **correctness**: a violation of C1 to C5 is a finding wherever it is seen, **provided the lease watchdog was present** (5.3 rule 11, F19). Timings and error rates are not valid |
| **Real rig (Tier 1)** | the four machines of 5.2, the release package, **no `-fault-dir`** (F3), the watchdog installed by the package | only operating-system faults: `kill`, `iptables`, `tc`, `dmsetup`, `fallocate`, `date`, `sysrq`, a hypervisor suspend | correctness and **timings** |

The real rig tests the shipped binary exactly as installed. The hook's deterministic fault points exist only on the in-process rig.

**The rig is shared in time (decision `P17-C-b`).** Chaos runs use the rented benchmark rig when it is not benchmarking; the two never overlap. After a chaos run the driver restores the rig to its qualified state before the next benchmark: `clean` removes every marker of the harness, the `describe` output is compared with the stored one, and a short A/A check (H6) confirms that the noise bound is unchanged. The cost: the lowest price, and no overlap in time.

**S2 under faults (decision `P17-C-c`).** S2 is **not** run through the random schedules or the full nemesis list. It is run through the failover workload W8 only, for a few faults: the kill of the primary's PostgreSQL instance (N1), the power off of the primary's server (N3), the isolation of the primary's server for longer than its detection time (N4), and the kill of the Patroni agent on the primary (the counterpart of N2), by the same Go driver, with the same timeouts and retry policy as S4. Measured: M1 (time to recover, per fault, with the detection settings printed, F1), M2 and the writes lost, the latter by the final read of H-append (the C3 form of the check). C1, C2, C4 and C5 have no counterpart on S2 (Patroni has no distributed transactions, no ledger, and no shards), and the result says that S2 was not run through the random schedules and why. The cost: a cheaper comparison that covers the headline question, and no statement about Patroni's behaviour under the random runs.

### 12.2 The clients, and what they record

Clients are goroutines of the **Go driver** (one per client connection) on the client machine of the rig (or in the test process on Tier 0). The same driver runs W8 and every chaos workload; pgbench runs none of them (8.0). Clients speak the PostgreSQL protocol, use the multi-host connection method of P5, never retry beyond one reconnect, and **issue operations on a fixed open-loop schedule per client** (an operation is due at a fixed time whether or not the previous one finished; a late one is recorded as late), so that the number of attempts does not collapse while clients wait in timeouts (the error counts of M2 are always printed with the number of attempts). Every operation is recorded at its **invocation** and at its **completion** with the monotonic clock of the client machine and the wall clock; a completion is `ok`, `fail` (the server said it did not happen: an error before the commit, a constraint violation, `KS001` with the transaction rolled back) or `info` (indeterminate: the connection was lost, or a timeout occurred, after the statement or the commit was sent). **`info` is never read as `fail`.**

### 12.3 What mechanism a fault exercises (the failover mechanisms, from the code)

The first draft treated every fault as a trigger of failover. The code says otherwise (F4, F20), and the experiment is designed around it. **Four mechanisms** can respond to a fault:

| Mechanism | What starts it | What it needs | Faults that exercise it |
|---|---|---|---|
| **L, local restart or none** | an instance dies while `kingresd` of its server is alive | `kingresd` supervises the instance (**[Needs verification]**: whether and how fast it restarts a crashed instance; `instance` package) | N1 (kill an instance), a SIGSTOP of the postmaster alone |
| **F, lease expiry and fencing** | a primary cannot renew its lease with a majority for `duration - margin` (10 s, 3 s, F4); the watchdog and `kingresd` stop its instance | the watchdog (F19) for a hung or dead `kingresd` | N2 (kill `kingresd`), N9 (SIGSTOP `kingresd`), N4 partition of one primary's server from the majority, clock offset (must change nothing, F4) |
| **A, automatic failover** | a **server** (not an instance) silent for at least `max(timeoutSeconds, 3 x failure-timeout)`: at least 30 s with the defaults and the contract's minimum (F4), a majority agreeing, the group having a ready standby, **not within the 5-minute cool-down** of the group, **not above `maxCount`** | the cluster setting `autoFailover.enabled` (off by default) | N3 power off, N4 isolating a whole server for longer than the effective timeout, N10 suspend, N2 with the instances also killed |
| **M, manual** | an administrator's switchover or failover through REST | | scheduled by the generator as an event of its own |

Consequences, each a rule of the harness: (1) **every event is labelled with the mechanism it exercised**, decided from what the monitor observed (an automatic failover task in the audit log, a lease loss event, an instance restart), not from what the schedule intended; M1 (12.6) is reported **per mechanism** and never mixed. (2) **Only events that reached an automatic failover decision count toward the exit criterion for automatic failover** (12.8). (3) The generator spaces events that can trigger **A** at least the cool-down (5 minutes) plus the observed time to a stable cluster apart for the same group, and the driver **resets the counter** (`resetAutoFailoverCounter`, `kingres_admin`, immediate) before each such event and sets `maxCount` to 100 (the contract's maximum) at the start; it records `eventsSinceReset` and `limitReached` in the history, and a run in which `limitReached` appears is marked, because the rest of its events were bound to produce the documented unavailability and would otherwise be read as recovery. (4) The default of `timeoutSeconds` is **[Needs verification]** (the contract shows 120 and 60 in its examples, 30 is the minimum, F4); the run records the value in force.

### 12.4 The faults (nemeses)

Each nemesis has `apply`, `heal` and a description of what it must not touch; `heal` is idempotent and is also called when the driver is interrupted. Every rule added to a host carries a marker (`--comment kingres-chaos`, a dedicated device-mapper name, a ballast file name) so that `kingres-bench clean` removes exactly what the harness made. All commands run as root on the rig's hosts (Tier 1 only, 5.3 rules 7, 8 and 10), started by the driver over SSH from the client machine; the moment of effect is the return of the SSH call, so the error bound on a recorded fault time is the SSH round trip (recorded). Every selector (the "primary of group g", "a streaming synchronous standby of g", "the map group primary", "the manager leader") is **resolved at the moment of the event** from the observed topology (13.3), never fixed in the schedule file.

| # | Nemesis | Mechanisms | Command on the real rig (**[Needs verification]** on the rig image) | On Tier 0 |
|---|---|---|---|---|
| N1 | Kill a PostgreSQL instance (primary of a group, a standby, the map group primary) | L | `kill -KILL <postmaster pid>` from `postmaster.pid` of the instance chosen at the event | harness-owned process, with id and start time |
| N2 | Kill `kingresd` (manager leader or not); optionally with its instances | F, A | `systemctl kill --kill-whom=main -s KILL kingres` | harness-owned process (only with the watchdog, 5.3 rule 11) |
| N3 | Power off a server (unsynced page cache lost) | A | `echo b > /proc/sysrq-trigger` or `echo o`; or the provider's hard stop | not on Tier 0 |
| N4 | Network partition: majority and minority sides, the map group's server cut off, one link, an asymmetric cut | F, A | `iptables -I INPUT -s <peer> -j DROP -m comment --comment kingres-chaos` and the same on `OUTPUT -d`, **all ports**, so that the internal API, PostgreSQL replication and clients are cut together (what `Isolate` does not do, F3) | the hook's `Isolate` and `Partition` only |
| N5 | Delay, jitter and loss on a link or interface | F | `tc qdisc add dev <if> root netem delay 100ms 30ms loss 2%`, per destination with a `prio` and a `u32` filter | not on Tier 0 |
| N6 | A slow or erroring disk | L, F | data on `/dev/mapper/kdata` (a `linear` target normally); `dmsetup reload` to `delay` (5, 50, 200 ms), `flakey` or `error`, then `resume` | not on Tier 0 |
| N7 | A full disk (data, WAL or the log directory) | L | `fallocate -l <free bytes> <dir>/chaos-ballast`; heal removes it | the tiny file system of 5.3 rule 9 |
| N8 | A small stepped clock, forward and backward by 1, 10 and 60 s | F (must change nothing: leases use the monotonic clock, F4) | `timedatectl set-ntp false; date -s '+<n> seconds'`; heal steps back and re-enables synchronisation | the hook's `clockOffsetMs` (it exercises the lease manager's clock only) |
| N8b | A **large** backward step (600 s) | none of the four: it is a **cluster-wide TLS outage** (certificates not yet valid between servers) and a test of recovery after it, listed apart and never counted as a lease test; not combined with W12 (its `now()` timestamps would be wrong) | as N8 | not on Tier 0 |
| N9 | A paused process (longer than the lease): `kingresd`, the postmaster, or both, 3 to 40 s | F (with the postmaster alone: L) | `kill -STOP`, then `kill -CONT` | harness-owned process |
| N10 | A suspended machine | A | the hypervisor's suspend and resume, or `kill -STOP` of every process of the host | not on Tier 0 |
| N11 | The watchdog stopped, or its lease file not writable | F | `kill -STOP` of `kingres-watchdog` together with N2 or N9 (the fencing that depends on it is then absent; the expected outcome is stated by the budget rule below) | not on Tier 0 |

Compound faults: two or three nemeses at once, including a fault **during** a whole rebalance, an export or an import, a map group switchover, or a bucket move at a drawn phase (the nemesis fires when polling `kingres.bucket_move.phase` shows the phase).

### 12.5 Fault budgets: classified from what happened, not from the schedule

The first draft computed a "within budget" or "beyond budget" class from the schedule before the run. That is wrong exactly when it matters: which instance is the primary of a group at event k depends on every earlier failover, on whether the old primary has been rebuilt as a standby (an old primary waits to be rebuilt, and its record counts as a planned standby for 30 minutes, `StandbyReplaceAfter`, F4), on the 30 s `StandbySyncGrace` after which the last standby leaves `synchronous_standby_names`, and on the cool-down and the cap of 12.3. A class fixed in advance either excuses a real loss or fails a legal one.

- **The class is computed live, from the observed history.** The monitor (13.3) records, at least every 500 ms, per group: the primary, the streaming standbys and their `sync_state`, and the value of `synchronous_standby_names`. A run is **within budget** until the first event applied **while the target group had no streaming synchronous standby**, or while no majority of servers could reach each other, or with a database durability other than `sync`, or during a window in which an earlier event's recovery was not complete (no stable cluster). From that event on the run is marked **beyond budget at event k**, and the mark names the event and the observation that exceeded the budget.
- **The rule for C3** (replaces the ambiguous wording of the first draft): *every acknowledged commit had at least one synchronous standby that was streaming at the acknowledgement and is still alive or was promoted.* In a within-budget run a lost acknowledged write is a violation. In a beyond-budget run the loss is excused **only** for operations whose acknowledgement lies after the named event, **only** up to what the failover's dry run announced, and a loss before that event (or above the announced bound) is a violation that names the observed event.
- **Pacing.** The next event is applied when the monitor shows a **stable cluster** (one primary per group, the expected standbys streaming, no open critical alert; the second figure of M1), with a timeout of 10 minutes after which the run records `no_stable_cluster` and applies the next event only in a run marked beyond budget. A fixed 20 to 120 s interval is a lower bound, not the pace.
- **Beyond budget** still has a standard: data loss and long unavailability are allowed only if the system said so (a failover plan verdict other than `none` that the run accepted, an incident in `kingres.dtx_incident`, an alert); a **silent** loss, a wrong acknowledgement, an undetected divergence (two primaries accepting writes, a chain that verifies yet differs from a published digest) is a violation. With N11 (no fencing) a deposed primary that keeps accepting writes is the expected outcome and is reported as "fencing absent", not as a violation.

### 12.6 Randomisation, seeds and reproduction

- A run starts from a **seed** (64-bit, printed first, recorded in the descriptor). The **schedule generator** is a pure function of the seed, the topology at the start and the parameters; it writes a **schedule file** (JSON) before the run. Events are of two kinds: **timed** (`{at_ms, nemesis, selector, args, heal_after_ms}`) and **triggered** (`{trigger: {kind, value}, nemesis, ...}`, for example "when a bucket move enters the phase `switching`", "when a failover task reaches a named step"): a triggered event has no offset, and the history records the **observed** time at which its trigger fired. A **replay** executes the timed events at their offsets and the triggered events at their triggers, and reproduces the injected faults, not the interleaving inside the system; the report of a replay says how many of n replays reproduced a violation. The selectors are resolved afresh in a replay (the topology may differ), and the history records what each resolved to.
- The PRNG is Go's `math/rand/v2` PCG source seeded from the seed (**[Needs verification]** that its stream is stable across Go versions; the schedule file, not the PRNG, is the reproducible artefact and is committed with a failing run).
- **Minimisation**: a failing schedule is shrunk by removing events one at a time (and shortening delays) while the failure reproduces within a bounded number of replays (optional step 14).
- **Every violation becomes a deterministic test** with a named fault point or a clustertest scenario in the existing suites (the roadmap's rule); the history and schedule are kept as the evidence in the work log.
- **Parameters of a run**: length (a soak is 4 hours), the mix of nemeses (weighted so that every mechanism of 12.3 gets its turn), the workloads (12.8), the number of clients (16 to 64), the system, whether the run is a replay.
- Runs are recorded runs and are **not** part of the local suite (the roadmap, task 5).

### 12.7 The measurements taken in every chaos run (not pass or fail)

- **M1, time to recover, per mechanism and per group**: from the **last successful** completion before the first failed or indeterminate operation of the affected key range to the **first successful** completion of a write after it, per group of S4 (only the group that lost its primary is unavailable; the other groups' availability is reported separately) and for the whole database in S2. A second figure, **time to a stable cluster**, until the topology shows one primary per group, the expected standbys streaming and no open critical alert. The **detection settings in force are printed beside every M1** (the headline is at the matched settings of `P17-F1`, with the defaults beside it): the lease duration, renewal and margin, `failure-timeout`, the effective timeout `max(timeoutSeconds, 3 x failure-timeout)`, the cool-down, `maxCount` and `eventsSinceReset`; for S2 `ttl`, `loop_wait`, `retry_timeout` and the floors of the pinned Patroni version (**[Needs verification]**).
- **M2, the errors seen by clients**: per second the number of **attempts** and the completions by class (`ok`, `fail` by SQLSTATE and message class, `info` by cause); the error rate during recovery windows and outside them (a failure outside a fault window is a finding by itself).
- **M3, the cost of recovery to the foreground**: the throughput after recovery against before.

### 12.8 The workloads of chaos

Separate from the performance workloads: they trade speed for evidence (unique values, a final read of everything).

| Id | Workload | Evidence |
|---|---|---|
| H-append | each client inserts rows `(k, client, seq)` into a plain distributed table with no unique constraint on `(client, seq)`, keys spread over all groups, `seq` increasing per client | the final read gives, per client, the set of `seq`: missing, duplicated, or present though the insert was `fail` |
| H-ledger | the same row shape inserted into a **ledger-enabled table whose key is chosen so that all its rows are in one group** (a separate workload: a ledger table that was distributed would turn every insert into a two-group transaction and mix C3 with C2) | C4 on the chain of that group |
| H-twin | a transaction writes **two rows with the same transaction id in two groups** and commits with two-phase commit | after quiescence both rows exist or neither (C2) |
| H-bank | transfers between accounts of different groups; `sum(balance)` constant | after quiescence the sum is unchanged (C2, C3). Reads **during** the run are not checked for atomicity (F11) |
| H-seq | `nextval` of a sequence of one group, stored with a unique index on the value in the same transaction | duplicates after failover (C5) |
| H-mono | **a versioned register per key** (single-group keys): a writer writes increasing versions, readers read; written and read through the primary path | the **stale-read check**: (1) a read that starts after a write of version v has completed returns a version at least v; (2) the reads of one client of one key never go backwards; (3) a read never returns a version nobody wrote. A deposed primary that serves a read after its lease ended, or a standby that serves an older value, is the classic failure of lease-based failover, and this check is what finds it. Full per-key linearizability (13.2) is optional on top |
| H-probe | one probe per instance every second through the instance's own port with a short `statement_timeout` from a superuser metrics connection | two instances of one group accepting writes (C1, 13.3) |

### 12.9 The exit criterion and what clean runs prove

Decision `P17-C-d` (decided 2026-11-30). The roadmap's recommendation was "a named number of long runs with the full nemesis list and zero violations of C1 to C5, and the repeated runs of the switchover tests at 100 of 100 on both majors". What zero violations in n runs proves is bounded (T5), and the first draft overstated it in four ways, corrected here:

1. **n is the number of independent trials.** A run repeated with the same seed replays the same schedule and is not independent. **All runs of the criterion have distinct seeds**, and n is the number of distinct schedules. 30 clean runs say "below about 10 percent per run" (95 percent confidence); 15 would say about 20 percent.
2. **The unit is a run of 4 hours, not a failover.** Events inside a run are not independent, so no per-event bound is claimed. What is claimed about automatic failover is **counted**: the number of events that **reached an automatic failover decision** (12.3), which is a small share of all events because of the cool-down, the cap and the 30 s floor. The statement written for the documents says both: "n runs, distinct seeds, k automatic failovers, no violation".
3. **Random runs bound only the distribution they draw.** A defect that needs a specific interleaving (a second fault at a named failover step, a partition during a task step) has a tiny probability under random timing. The criterion therefore **also requires a list of targeted scenarios to have passed**: those of F9 (failure at each of the five phases of a move with each of the target dying, the source dying, the map group primary dying and the network cut; a map group switchover with a fault; a failover during an export and an import; two failures at once), each by the deterministic fault points of Tier 0 or the triggered events of 12.6, on both majors.
4. **The switchover criterion** is not "100 of 100". `limitations.md` line 36 records 95 of 95 on PostgreSQL 19 and 93 of 95 on 18 on an overloaded machine, one failure being a task that failed after the promotion and was since fixed. The criterion is **no safety violation and no unexplained failure** in at least 100 repetitions on the Tier 1 rig (not an overloaded one), where a rollback with `switchover_unproven` under overload is reported and not counted as a failure only if the cause is shown to be the load.

**Decided (C-d, with B6).** On the major that gets the soak: **30 within-budget runs of 4 hours** on the Tier 1 rig (120 rig-hours), all with distinct seeds, **every nemesis class at least 20 times in total**, **at least 150 events that reached an automatic failover decision**, the stale-read check of H-mono and C1 to C5 with **zero violations**, **plus 10 beyond-budget runs** (judged by the standard of 12.5, where a silent loss is still a violation), which together are **160 rig-hours**. On **both majors**: the targeted scenarios of point 3 passed, and **100 clean switchover repetitions** on an unloaded Tier 1 rig (point 4). The statement is written with the number, the bound, the failover count and the date. The cost: about 160 rig-hours per soaked major and a bound below 10 percent per run, stated with the failover count.

**The second major (decision `P17-B6`).** The ceiling pays the soak on **one** major. The other major gets the **short correctness chaos** (the Tier 0 runs of 5.3 within 4 GiB, and the targeted scenarios and the switchover repetitions on the rig, which C-d asks for on both) and the **sentinel set**. Its statement carries its own, lower number of runs and its weaker bound (3 divided by n, T5), and it claims nothing that the first major's statement claims. **Whether the default of automatic failover may be switched on for the second major on that statement is not decided here** (21.1): C-d asks for the evidence per major and B6 pays it for one. The major that gets the soak is named when the campaign is planned (21.1).

### 12.10 Safety of the chaos runs themselves

- The Tier 1 rig is never connected to anything else; its hosts have no route to a production network. The Tier 0 safety contract of 5.3 holds for the developer's machine.
- `iptables` rules are inserted at the head of the chain with a comment marker; before every run the driver verifies that the chains hold no leftover rule, and after every run (and on `SIGINT`) it removes its own.
- Fault commands have a **dead-man timer**: a nemesis not healed within `heal_after_ms` plus a margin is healed by a timer on the host, armed with the fault: `systemd-run --on-active` when the host runs systemd, otherwise a `setsid` shell that sleeps and then heals. `prepare-host.sh` **tests the mechanism at setup** (arms and fires a harmless timer and checks it fired) and records which one the host has; a host where neither works is not used for chaos.
- A run on the real rig starts only after the descriptor and the **settings gate** pass, the build is verified (`-fault-dir` absent from the unit and the environment file, F3; the watchdog present), the ledger digests are exported (13.6), and `autoFailover` settings are set as 12.3 says.

## 13. The history checker and the checks C1 to C5

### 13.1 The history and what is checked

The history is a JSON-lines file: per operation `{id, client, workload, op, key, value, invoke_ns, complete_ns, wall_invoke, wall_complete, type, sqlstate, error, host, group}`, plus the **observations** of the monitors (topology polls, probes, the final reads) as their own record types. It is written by the driver and is the only input of the checker; `chaos check` runs on a history file alone, so a history from the real rig can be checked and re-checked on a laptop and a failing one can be a test fixture.

What the checker checks is bounded by what KingresDB guarantees (F11): per-key behaviour of single-group operations, the atomicity of a distributed transaction **at quiescence**, the durability of acknowledged commits under a synchronous standby, ownership, the ledger and sequences. It does **not** check serializability or snapshot isolation across groups; phase 8 adds that on this harness with its own twin-row detector (F10). **The claim this phase can support is therefore worded as: no acknowledged write lost under a synchronous standby, no duplicate, no write accepted by two primaries, no half-committed distributed transaction at quiescence, no chain that disagrees with a published digest, and no stale single-key read after a completed write (H-mono). It is not worded "failover is proven"**; read-your-write across a failover for multi-key statements and anything across groups is not tested.

### 13.2 Own checker (decided: `P17-C-a`)

**Decided (C-a):** write a small checker in Go, next to the cluster tests (`internal/chaos`), for three reasons: the faults, the REST topology and the cluster tests are Go; the guarantees to check are few and specific (a set-membership check, a pairing check, a sum, a uniqueness check, probes); and Jepsen is a Clojure/JVM framework with its own licence and build chain (T4, **[Needs verification]**), which the project would have to adopt in its rig and its documentation for a harness that needs perhaps 1500 lines. What is taken from Jepsen is the method (invoke/complete records with indeterminate results, unique values, check the final state, the list-append idea). The cost: one language and one build, and the project owns the checker and must test it with deliberate defects (13.8).

The stale-read check of H-mono (12.8) is part of the exit criterion and is built in step 4; **full per-key linearizability** is the one part where a library earns its keep, and the owner decided (C-a) that the project **implements it itself**, in step 14, after the set and pairing checks have found what they find: the Wing and Gong style search with the usual memoisation of Lowe in the checker (a few hundred lines; per key, because keys are independent, so histories of tens of thousands of operations are practical). No linearizability library is used (neither Porcupine nor another), so no licence question arises.

### 13.3 C1, shard ownership

Two monitors, because the roadmap asks for "one primary per group at any moment" and "the bucket map and the catalog term agree on every server":

1. **Probe monitor (split brain).** Every second each instance of each group is probed (H-probe). A probe is **suspect** when two instances of one group both completed a probe write with overlapping windows; the overlap is defined on the **completion** times widened by the maximum clock error of the rig (printed with the window width), because with a statement timeout of seconds and a 1 s cadence the old primary's last acknowledgement and the new primary's first write can overlap without both being primary, and a split brain shorter than the cadence is missed (the limit is stated). **Proof** is only the second check: after the run, the probe rows on the surviving primary are compared with the acknowledged probe writes, and an acknowledged probe row that is missing is a write that a second timeline accepted and `pg_rewind` removed. A suspect without that proof is reported as `split_brain_suspected`, not as a violation of C1.
2. **Topology monitor.** Every 500 ms the monitor reads `GET` of the topology and the lease state from every server that answers: the group's primary, the catalog term, the map version (**[Needs verification]** which REST fields and the internal `GET /lease/state` hold each; if the public API does not expose the term, the instance-level `kingres.catalog_status` (F-level README: "The catalog term") is read through the monitor connection). Violations: a group with two primaries claimed by servers that **both hold a valid lease** at one instant; a catalog term that decreases; after quiescence, the catalog term, the map version and the placement of every bucket not equal on every instance.

### 13.4 C2, pending transactions

- After the final heal and a bounded quiescence wait (the topology is stable, `check_cluster()` shows no prepared transaction older than the threshold; the wait is bounded and a timeout is itself the violation `no_quiescence`), **H-twin**: every acknowledged transaction has both rows; a transaction with `info` has both or none; a transaction with `fail` has neither; exactly one row is a violation `half_committed`.
- **H-bank**: the sum of balances equals the initial sum at quiescence; any difference is a violation, except in a beyond-budget run where a `kingres.dtx_incident` of kind `prepared_rolled_back_after_failover` or `participant_lost_committed_transaction` accounts for it (F6): the checker matches the incidents to the transfers by the identifiers it can read, and **an anomaly with no incident is a violation, an incident with no anomaly is reported as informational**.
- `pg_prepared_xacts` on every instance is empty at quiescence (or holds only what `check_cluster()` calls pending and a recovery pass clears; the check waits one recovery interval).

### 13.5 C3, replication

Within budget with a synchronous standby: **zero acknowledged writes lost**: every `ok` insert of H-append is present in the final read. `info` inserts may be present or absent. A `fail` insert present in the final state is a violation (a "phantom"). In a beyond-budget run (async or both copies): the loss is allowed only up to what the failover's dry run announced (the plan's verdict and positions, F6 and the guide's description of `asyncOnly` and `possible`): the checker reads the plan and the report from the REST audit, and the lost count above the announced bound is a violation. Duplicates (`seq` present twice) are a violation in every class.

### 13.6 C4, the ledger

Before the run, the driver exports the digests of every group (the ledger head and the published digest log) to the client machine, outside the cluster. At the end: `ledger_verify` of every ledger table; the offline verifier `kingres-verify` (the standalone program of `kingres/verifier`, which does not trust the database) checks the chain of every group against the digests exported before the fault and the digests published during the run; **a chain shorter than what was published stops the publication with the alert `ledgerChainDiverged`** (roadmap); the check reads that alert too. Violations: a chain that does not verify, a chain shorter or different from a digest exported earlier without that alert, an acknowledged ledger row missing from the chain. The ledger runs on its own workload H-ledger (rows of one group, so that C3 and C2 are not mixed into it).

### 13.7 C5, sequences

The repository does not document what a sequence does across a failover (the roadmap's own statement; the README was not found to say it either, **[Needs verification]** by a search of the guide at build time). From PostgreSQL (P4): a sequence logs 32 values ahead, so after a promotion that has replayed that WAL record the sequence resumes at or beyond the last value ever handed out (values are skipped, never repeated); if the record was not received (an asynchronous standby, or a loss within budget excluded by C3), repeats are possible. **The task of C5 is to define the behaviour and then test it.** Definition proposed here, to be written into the guide when the test passes: *with a synchronous standby, a sequence never hands out a value twice across a failover of its group; values may be skipped; with an asynchronous standby it may repeat values from the last 32 handed out plus the unreplicated tail; sequences are per node and values are not unique across groups.* Test: H-seq with a unique index on the value; a within-budget run must show **zero duplicates**; a beyond-budget async run may show duplicates, and the checker reports the count and compares with the tail announced by the failover plan. Cross-group duplicates (two groups handing out the same value) are not a violation of C5 and are listed separately because they are the documented behaviour of node-local sequences, **[Needs verification]** against the guide's wording.

### 13.8 What the checker is tested against

The checker has **negative controls**: histories generated from a model with an injected defect (a dropped acknowledged write, a duplicated write, a phantom, a half-committed pair, a sum off by one, two writable primaries at one instant, a shorter chain, a repeated sequence value) and the checker must flag exactly that defect and nothing else; and **positive controls**, histories with only legal `info` ambiguity, which must pass. The phase 8 design requires the same of its harness (negative controls that fail on a broken build, F10). A run of the whole harness against a deliberately broken build (a build with the synchronous commit confirmation disabled, if the test hooks allow; otherwise the model) is part of the acceptance of step 11.

## 14. Results: storage, comparison, publication

### 14.1 What is stored and where

`kingres/bench/results/<yyyy-mm-dd>-<kind>-<rig>-<n>/` holds, for a run: `run.json` (7.2), `summary.json` (the figures, machine readable), `summary.md` (a generated table with the setup line), `SHA256SUMS` and, for a chaos run, `schedule.json` and the checker's verdict. **The raw files** (the per-transaction logs, the collector series, the full history) are large; they are packed (`raw.tar.zst`) and **not committed**: the repository holds `raw.sha256` and the name of the archive, and the archive itself is kept on the project's storage and attached as an asset to the product release that the run supports (a release asset, not a tag: tags are for releases only, F18). An archive can be verified against the committed hash. A history that exposed a violation is small and is committed as a test fixture with the fix.

`campaigns/<name>.md` lists the run ids of a campaign, the valid and the invalid ones with their reasons (H9), the rig, the product commit and the `limits` paragraph (H11).

### 14.2 Statistics

Per figure: n, the median, the minimum, the maximum, and the spread (maximum minus minimum over the median). Percentiles of latency are computed from the per-transaction logs (full or sampled, recorded); they are computed per repetition and then the median across repetitions is reported with the range, never a percentile of the pooled repetitions. The A/A noise bound (H6) of the rig and workload is stored with the rig. The comparison verdict (H2) is one of: **faster / slower** (ranges separate and the difference is larger than three times the noise bound), **no difference shown** (otherwise), **not comparable** (14.3). The tool prints the numbers and the verdict, never a bare ratio.

### 14.3 Comparing two versions or two builds

`kingres-bench compare <run-a> <run-b>` requires the same **comparability key**: the rig id and the hash of its `describe` output (hardware, kernel, sysctl, THP, device figures), the workload id and the hash of its scripts and commands, the hash of `pg-common.conf` and an empty settings diff other than the declared variable (the build, the PostgreSQL major, or a setting), the data size and the duration. If any component differs it prints `not comparable: <which>` and exits non-zero; no figure is printed. A comparison **between rigs** is never made by the tool: absolute figures of different rigs sit in separate tables.

The **release comparison** (Part 2 regression rule): the sentinel set (15.5) is run on the same rig for the new release and for the previous one **in the same campaign, interleaved**, because the rig drifts between months; the previous release's old numbers are not reused.

### 14.4 Publication

1. **Where.** The summary of a campaign that the owner has decided to publish (item 3) goes into `kingres/docs/` as a dated page under a new directory `kingres/docs/benchmarks/` (a page per campaign, named by date and rig; the document rules of `dev/documentation.md` apply: English, one source of truth, the setup beside every table), into the **wiki** as a page per release that links to it (the project's rule: the wiki is updated after each pushed part), and into the guide's `limitations.md`, where the sentence "there is no cluster benchmark and no random chaos run" (line 35) is replaced by a link and a statement of what was measured. The CHANGELOG entry of a release names the campaign and the date, not a figure without its setup.
2. **Format of a figure in prose:** `12,340 tps (median of 5, range 12,100 to 12,520; S4, three servers, rig R1, PostgreSQL 18.7, KingresDB <version> at <commit>, 2026-12-10, run <id>)`. A table has a "setup" line under it (H1).
3. **Who may publish (decisions `P17-P1` and `P17-P2`).** **The owner decides for each campaign whether it is published.** A campaign goes to the owner before anything leaves the project, including one that shows KingresDB slower or less safe than the baseline; a finding that shows a safety problem is reported to the owner before anything public. What holds whatever the owner decides: (a) a published figure always carries its setup and its spread (H1 to H3, H11); (b) **a campaign that is not published is still recorded in the work log**: its id, the rig, the commit, the counts of valid and invalid runs, the owner's decision with its date, and the findings that became tasks; its results and raw archives stay on the project's storage and are not placed in the public repository or the wiki until the owner decides; (c) **[Design rule, to be confirmed by the owner]** the decision is for a whole campaign, never for a selection of figures within one, so that a published campaign is not selective (H9). The cost of P1: no standing rule to point to if a result is questioned later; (a) and (b) are what can be pointed to. **Names (P2):** published tables name Patroni and Citus. Before the first publication a **named outside expert whom the owner chooses** reviews the baseline configuration (H12); no figure of S2 against S4 is published before the review has taken place and its remarks are answered in the repository. The cost: a delay, and possibly a fee.
4. **What is never published**: figures from Tier 0, figures of a client-bound run, a figure without a valid descriptor, a comparison between rigs.

## 15. Part 2: performance work

### 15.1 From a measurement to a finding

Every campaign ends with a **findings pass**: the slowest results and the largest gaps (a path against its fallback in W4 and W5, a workload on S4 against S1, a phase of a move in W7 that costs the most, a nemesis whose recovery is the longest) are listed. For each, a **finding record** is written in `kingres/bench/results/<run>/findings.md` and summarised in the register `kingres/bench/FINDINGS.md`. A record has: id (`PF-nnn`), the workload, the system, the metric and its figures with the run id, **evidence of where the time goes** (the profile, not a guess), a hypothesis, the expected gain, the cost and risk of a fix, the rule that it keeps the fallback (ADR 0022), and a status (open, task made, fixed, wontfix with the reason).

### 15.2 How to find where the time goes

- **Waiting versus running**: the wait event samples of `pg_stat_activity` (collected in 7.4) and `pg_stat_statements` (in the tree) over the measured interval.
- **On CPU**: `perf record -g -p <pid>` (the `linux-tools` package, a system tool on the rig) on the busiest backend, and on `kingresd` (a Go program: `perf` or its `pprof` support if the control plane exposes it, **[Needs verification]** whether `net/http/pprof` is reachable on the rig's `kingresd`; otherwise `go test -bench` of the package). A **separate profiling build** with frame pointers is used for profiling; **the figures of a measurement always come from the release build**, never from the profiling build.
- **Plan level**: `EXPLAIN (ANALYZE, BUFFERS, VERBOSE)` on the statement, on each node, to see rows moved to the origin, the path chosen, and the time per node.
- **Counts of calls and bytes between servers** from the router and the distributed scan's own instrumentation (**[Needs verification]** what counters exist; where none exists, adding a counter is the first task of such a finding).

### 15.3 From a finding to a task

A finding becomes a task in the roadmap and the work log when **all** hold: it reproduces in at least three repetitions beyond the noise bound; the profile attributes at least 10 percent of the workload's time or latency to the thing to change (a smaller one is recorded and left); the fix keeps the complete scan as the fallback and only adds a faster path (ADR 0022); and the cost is stated. Tasks are ranked by (relevance of the workload to what users do) x (attributable share) / (risk of the change). The candidate areas in the roadmap (the complete scan that moves rows; statements that are not pushed down; the limits of the repartitioned join: two moved tables at once, a broadcast table of which no column is needed, the 64 MB default of `repartition_max_bytes`) are **candidates until a measurement says otherwise**: W4 and W5 with their switches give the first numbers.

### 15.4 The rule: a performance change needs a measurement before and after

1. A change that is made for speed is accepted only with an **interleaved A/B on the same rig in the same session**: the build before and the build after installed side by side as two private installations (each its own copy; the shared installations of the developer's machine are never written to, the owner's rule), the same workload and descriptor, alternating, five repetitions. The "before" figure is **not** taken from an older table.
2. The gain must exceed three times the noise bound (H6) and the ranges must separate (H2).
3. **No workload of the sentinel set (15.5) may lose beyond its bound** (the bound is the larger of 5 percent and three times its noise bound).
4. The correctness suites of the area pass on both majors (the extension's regression and TAP tests; `ext-majors.sh` already runs both), and H8's digests are equal.
5. The record of the change in the work log carries the run ids of both arms. A performance change without them is not done (the project's "definition of done" in `testing.md`, extended by one line).
6. On Tier 0 an A/B is a **first filter**: it may reject a change early; it cannot accept one for a published claim.

### 15.5 The regression rule and the sentinel set

Before a release, the **sentinel set** is rerun on the Tier 1 rig against the previous release (14.3): W1 read, write and mixed at the middle load; W2a routed; W3 at p = 5; four statements of W5 (one aggregate, one join, one ordered limit, one scan); W6 `COPY` with 16 streams; one W7 move (512 MB, idle) with its WAL figures; one columnar scan of W11; plus the failover time of W8 for S4 at the matched settings of F1, with the defaults beside it. About 10 rig-hours. A result worse beyond its bound is a **finding** (decision `P17-R1`: a finding and not an automatic block; it is written up with its figures, and the owner decides for each release whether to ship, to fix first, or to waive it with a reason in the changelog; the cost is that it depends on the owner's judgment each time). The sentinel set is fixed in `campaigns/sentinel.md` and changes only with a note. Because phase 17 comes last (T1), the sentinel set first runs for the releases that follow it; no earlier release has one.

## 16. Failure table of the tooling

| What goes wrong | What it does to a result | Detection | Handling |
|---|---|---|---|
| The client machine saturates (CPU, NIC) | The figure is the client's limit | H5 collector | Run marked client bound, excluded; more clients or a second client machine |
| A system is not configured as intended (a setting differs, TLS off) | An unfair comparison | The settings gate (H4) | Run refuses to start; the diff is shown |
| A host drifts (thermal limit, a noisy neighbour, a degraded disk) | Slow runs in the middle of a campaign | A/A at the start and the end of a campaign; the interleaved order; per-repetition spread | The campaign file lists the A/A pair; a drift above the bound invalidates the runs between |
| Data directory or WAL fills during a run | PostgreSQL stops; a spurious "result" | The collector's `df`, a floor check before each repetition | The run is stopped and marked; the sizes of 5.2 leave room; Tier 0 caps (5.3) |
| The load generator runs on Tier 0 and fills C: | WSL stops | The free-space refusal (5.3 rule 1) | Refusal; `clean` |
| Patroni or etcd misconfigured | A weak baseline | Review (H12), the configuration page references, a failover smoke test before the rig is used | The configuration is fixed and the runs repeated |
| The wrong system is under test (a leftover instance on a port) | Figures of the wrong system | The descriptor reads `version()` and the topology of the system from the endpoint before and after the run | The run is invalid when they differ |
| A query's plan changed path | The label is wrong | The `EXPLAIN` assertion (8.0) | Run invalid |
| A nemesis cannot be healed (the driver dies) | A host stays cut off | The dead-man timer (12.10) and `clean` | Healed by the timer; the run is marked |
| A fault is not available on the rig (no `netem`, no `dm-delay` on WSL) | A class of faults is not covered | The nemesis says "not available" and the run records it | The coverage is part of the campaign file; a campaign that claims coverage must have run it |
| Clock offsets between the client and the servers distort M1 | The time to recover is off by the offset | `chronyc tracking` of every host before and after | The offset bound is printed beside M1; faults are timed on the client's clock only |
| The checker accepts a bad history | A false pass | The negative controls (13.8) | The control is a test; a failing one blocks the release of the tool |
| Indeterminate operations read as failed | Lost writes missed, or phantoms reported | The `info` class is separate (12.2) | Tested by positive controls |
| A random run finds nothing for a long time | False comfort | The bound of 12.9 | The number of runs and the bound are always stated |
| A destructive script acts on the wrong object (the marker matches something else, a path outside the harness root) | Data or a host damaged | The marker files and the host list (5.3 rule 10) | Scripts refuse unless host and marker agree; `clean` is a dry run unless `--yes` |
| Tier 0 fills the budget or C: | WSL or Windows stops | The watcher of 5.3 rule 2; the size-limited file system | Run stops at 85 percent of the budget; C: free below 25 GB stops it |
| A fault is applied to the host network of the laptop | Every tool of the developer is disturbed | Tier 0 never runs `iptables`, `tc` or `nft` (5.3 rule 7) | Not available on Tier 0 |
| The lease watchdog is missing on a chaos run | A split brain that is an artefact | The start check (5.3 rule 11) | Run refused, or labelled `no_fencing` |
| The automatic failover counter reaches `maxCount` or the cool-down is running | The rest of a soak measures documented unavailability, not recovery | `eventsSinceReset`, `limitReached` in the history (12.3) | Counter reset before each event; the run is marked |
| The write window holds no checkpoint | A flattering figure | The checkpoint check of 8.0 | Run rejected |
| A write script affects no rows | A figure of the wrong work | The rows-affected check of 8.0 | Workload invalid on that system |
| Results overwritten or lost | Figures that cannot be checked | `SHA256SUMS`, the archive hash in the repository | A run is never rewritten; a new run id is made |

## 17. Test plan of the tooling

The benchmark is itself code and has tests; **they run locally** (no network, no rig).

1. **Unit tests (Go, `-race`)** of `internal/bench`: statistics (median, range, percentile from a log, the pooled-versus-per-repetition rule), the comparison verdicts with overlapping, touching and separate ranges and with the noise bound, the comparability key (each component changed in turn gives `not comparable`), the descriptor schema (each missing field refuses the report, H1), the bare-word check of H10, the settings-gate diff with the allowed list, the sampling-rate bookkeeping, the **Tier 0 safety contract of 5.3**, each rule with a test (the budget watcher stops a run that is filled on purpose and heals its faults; the budget sum refuses a run that would exceed 70 percent; the C: free-space floors, with a fake `df`; a prefix without the marker is refused by `install`; a destructive script on a host without the marker exits before acting; `clean` is a dry run without `--yes`; no Tier 0 script contains `iptables`, `nft`, `tc`, `dmsetup`, `sysrq` or `date -s` outside the Tier 1 directory, checked by a test that scans the scripts; the Tier 0 settings file is refused when the rig tier is not `tier0`), the checkpoint check and the rows-affected check of 8.0, and the mechanism labelling of 12.3.
2. **Unit tests of `internal/chaos`**: the schedule generator (the same seed gives the same file; different seeds differ; every event has a heal; the budget class is computed correctly for hand-made schedules, including two failures at once), the history reader, and **the checker's negative and positive controls** of 13.8, one test per defect (C1 split brain with and without the lost-after-rewind proof, C1 term going back, C3 and H-mono stale read, C3 excused loss only after the named event of a beyond-budget run, the live budget class computed from a recorded topology, C2 half-committed, C2 sum off, C3 lost write, C3 phantom, C3 duplicate, C4 shorter chain, C5 repeated value), and the matching of incidents to anomalies in beyond-budget histories.
3. **Script tests**: each shell script has a `--dry-run` that prints its commands; the nemesis scripts are run in dry-run in a test and their commands compared with a golden file; `kingres-bench clean` is tested on a scratch directory and a fake rule list.
4. **The in-process smoke** (`kingres-bench selftest`): on the dev rig, S1 and S3 and a three-server S4 each run W1, W2a, W4 and W6 at the Tier 0 size for 30 seconds, and the digests of W4 and W5 are compared (H8); a chaos run of 5 minutes with a fixed seed kills and pauses, and the checker passes; then the same run with a **mutant** (a client that drops an acknowledged insert from its own history) and the checker must fail. Run on **both majors** with `KINGRES_PG18` and `KINGRES_PG19` as `ext-majors.sh` does.
5. **The A/A qualification** of every rig (H6), recorded once per rig and again when its hardware or image changes.
6. **Acceptance of step 11 (first real chaos run)**: a run against a deliberately broken configuration (the synchronous standby removed from `synchronous_standby_names` by hand with a primary kill) must be reported by the checker as C3 loss beyond the announced bound or as the corresponding plan verdict; the checker detecting a real, constructed fault is the proof that the harness would detect an accidental one.
7. **Only what changed is retested** (the owner's rule): a change to `internal/bench` runs its package's tests and the smoke that touches it; the whole of 4 is not repeated.

## 18. Cost and time of the runs

Estimates from arithmetic, **not measurements**; the first campaign's own figures replace them. The first draft counted too few cells (it said "6 to 8 days"); the count is now shown.

**Cost of one system-run** (a load, a warm-up, then the windows of the ladder back to back, 8.0): a write workload costs load + 10 min warm-up + k windows of 12 min (15 min for *spills*); a read-only workload uses 5-minute windows. For W1 at *fits*: load 10 min + warm-up 10 + 4 windows (closed 4, 32, 128 clients and one open-loop rate) x 12 = **68 min**. At *spills* (load about 2 hours, two windows of 15 min): about **160 min**.

**The minimum first campaign** (systems S1, S2-2c, S3, S4; three repetitions; prepared statements; 3 closed levels and one open-loop rate):

| Item | Arithmetic | Hours |
|---|---|---|
| Rig qualification: `describe`, `fio`, the A/A of each workload class (read, write, analytic, load) | | 24 |
| W1 fits, mixes 90/10 and 0/100 | 68 min x 3 reps x 4 systems x 2 mixes; plus the equal-total variant of S4 | 31 |
| W1 spills, mix 90/10 | 160 min x 3 x 4 | 32 |
| W2a fits (one mix, plus the equal-total S4) | 68 x 3 x 4 + 17 | 17 |
| W2a spills | 160 x 3 x 4 | 32 |
| W3 at p = 0, 5, 25 on S4 and one S2 run | 32 min x 3 x 3 + 1 h | 6 |
| W6 (three load variants) | about 10 min x 3 x 3 reps x 4 systems | 6 |
| W4 (five paths and their fallbacks, 3 systems) | | 6 |
| W5 fits, 4 systems; spills with one repetition | | 24 |
| W7 (3 bucket sizes x idle and 50 percent load x 3 reps, one hour each) | | 18 |
| W8 (3 systems x 3 mechanisms x 5 failovers x 15 min) | | 11 |
| Sum | | about 207 |
| Setup, debugging, reruns of invalid runs (20 percent) | | about 40 |
| **Total** | **about 250 rig-hours, ten days of continuous running; plan three weeks elapsed** | |

The **full matrix** (six systems with S1b and S2-3h, three mixes, the full ladder and three open-loop rates, both sizes, five repetitions) is roughly six to eight times larger: of the order of **1,500 rig-hours**. It is run in stages after the first campaign, headline cells first (five repetitions for the cells that are published), and is not promised.

- **Chaos soak**: 4 hours per run; the decision of 12.9 (C-d, B6) is 30 within-budget and 10 beyond-budget runs on **one** major: **160 rig-hours** (the second major is not soaked; it gets the short correctness chaos and the sentinel set).
- **Sentinel set per release**: about 10 rig-hours (15.5).
- **Machine-hours and the ceiling (decisions `P17-B1`, `P17-B6`):** four machines x (250 + 160) = **1,640 machine-hours** for the first campaign and the soak of one major, which is the ceiling the owner set. The price per machine-hour is the provider's and is not estimated here. **Not inside that figure** (rough estimates, to be replaced by the first campaign's own hours): the Citus campaign of B3 (about 25 rig-hours, about 100 machine-hours: one more system on W2a to W6, a quarter of the matching rows of the table above), and the targeted scenarios and the 100 switchover repetitions that C-d asks for on **both** majors (about 25 rig-hours per major, about 200 machine-hours for both). That is **about 300 machine-hours above the ceiling**, a gap the owner has not been asked about (21.1). Order of cuts if the ceiling stays: the extra Citus workloads beyond W2a and W5, the equal-total variants, the *spills* size of W5, the beyond-budget runs.
- **Dev machine** time: the Tier 0 smoke takes minutes; in-process chaos runs of 30 to 60 minutes are the everyday use within the 4 GiB budget (L1).

Since a rented rig is a cost, the order of work (section 19) puts everything that can be done on Tier 0 within its safety contract first (the checker, the generator, the scripts in dry-run, the self-test), so that rented time is spent only on runs that cannot be done without it.

## 19. Build order

No step changes the REST contract or the system database, so no step has to take turns with other phases on `openapi.yaml` or the migration numbers (phases 19 and 20 take those); the places where this phase meets others are marked.

**Phase 17 starts only after phases 22, 23 and 24 and every earlier phase planned for a release are done, as the last item of release 0.4.0 (decision `P17-T1`, [ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md));** no step of it is built earlier, apart from the thin harness that phase 20 builds for its own measurements (section 9).

1. **Layout and the common core.** Create `kingres/bench/`, `internal/bench` and `cmd/kingres-bench` with the descriptor, the statistics, `compare`, `report`, the settings-gate diff, and `repository-layout.md` and `dev/documentation.md` updated. *Meets phase 20*: its scripts go here (section 9; whichever phase comes first creates the directory). Verified by the unit tests of 17.1.
2. **Tier 0 systems and the first workloads.** `rig/` and `systems/s1`, `s3`, `s4` for the dev rig (three servers on loopback as `clustertest` makes them), W1, W2a, W6 and `selftest`. Verified by 17.4 on both majors, and by the A/A on the dev machine (the noise bound of the dev rig is recorded).
3. **Trial on WSL2, within the safety contract of 5.3.** One short session that checks whether the machine allows the 4 GiB budget (L1): a loop mount of a size-limited file system (and the tmpfs fallback), a private network namespace with a virtual cable that can be removed without a trace, and the lease watchdog next to the test `kingresd`; that `clustertest` can place two groups on three servers (5.3 rule 3); that one private install and the four-instance cluster stay below 70 percent of 4 GiB; and that the driver's budget watcher stops a run that is filled on purpose, with C: untouched. The nemeses that the contract excludes are **not tried** on the laptop; their commands are tried on the Tier 1 rig image at step 5. **[Needs verification]** items of 5.3 closed or marked "not available".
4. **The history, the checker and the schedule generator** (`internal/chaos`), the in-process nemeses allowed by the contract (kills and pauses of harness-owned processes, `Isolate`, `Partition`, clock offset, a bucket move at a chosen phase), the **mechanism labelling and the live budget class** (12.3, 12.5) and the first chaos workloads H-append, H-twin, H-probe, H-mono, with every control of 13.8. Verified by 17.2 and the mutant of 17.4. *Meets phase 8*: if P8-T exists, extend it; if not, this is the harness P8-T builds on (roadmap, Part 3 task 1). Chaos runs on Tier 0 start here, **within the 4 GiB budget (L1)**, and every violation is handled by 12.6.
5. **The real rig.** The rig is rented (`P17-B1`, within the ceiling of `P17-B6`); `prepare-host.sh`, `describe`, the `fio` description, the data device layout (the `kdata` device-mapper device), the A/A qualification. Verified by the A/A bound (H6) below 3 percent for W1 read on S1 or the cause found.
6. **The S2 install and the settings gate across the first four systems**: Patroni and etcd pinned, the configuration reviewed against its own documentation, a failover smoke test; the gate shows an empty unexplained diff. (S5 comes in step 10b, after the first campaign.)
7. **First campaign, part one**: W1, W2a, W6, W3 on all systems at both sizes. First publication of figures follows the rules of 14.4 (internal review first).
8. **W4, W5, W2b** and their digests; the first findings pass (15.1).
9. **W7 and the collectors for moves** (10), including the check that the table records phase times, and the first measurement of the WAL a move generates; the answers go into the README of `kingres_shard` ("What a move blocks", "Limits") and the operator guide with their setup.
10. **W11, W12, W13** (11), and the label of `P17-B5` ("not shown to help for this use") for each extension without a measured gain.
10b. **Citus (S5), after the first campaign (`P17-B3`)**: its licence and supported majors checked (T6), the install script, the configuration with the documentation page of each setting, the settings gate, and W2a to W6 on S5 at the sizes of B4, as a second campaign. Its figures go to the owner under P1 like any other.
11. **The real-rig nemeses and the chaos runs**: the nemesis scripts (12.4), the dead-man timers and their setup test, the topology and ledger monitors (13.3, 13.6), W8 by the Go driver, the reset of the automatic failover counter, and the acceptance run of 17.6. Both PostgreSQL majors for the correctness runs; the soak on one major only (`P17-B6`); S2 only through W8 (`P17-C-c`).
12. **Review of the baseline configurations by the outside expert whom the owner chooses (`P17-P2`) and, when the owner decides to publish the campaign (`P17-P1`), the first publication of S2 against S4 figures** (H12).
13. **W9 and W10** (Tier 2 for W9), if the owner approves the rig.
14. **Optional: the per-key linearizability checker (full per-key linearizability on top of H-mono), schedule minimisation.**
15. **The long chaos campaign** of 12.9 and the statement of `P17-C-d`, with the number of runs and the bound of each major; the guide's statement on two failures at once and on faults during a rebalance, and the work log entry that carries the seeds and the bound.
16. **The release rule**: the sentinel set and its comparison become a step of `dev/releases.md` (`P17-R1`: a regression is a finding and the owner decides; it never blocks by itself); the Part 2 loop (15) runs from the first findings onward, each task with its A/B.
17. **Documents**: `limitations.md` line 35 replaced; the README of `kingres_shard` and the guide get the measured statements; the wiki page of the campaign; the status row of phase 17 in the architecture document; `repository-layout.md`; the work log.

## 20. Alerts, metrics, audit, roles, upgrade, CLI

None of the product changes. The tool reads `/metrics` and the REST topology that exist, with a normal administrator's credentials of the rig; nothing new is audited, no new role is needed, a benchmark user on the rig is a `kingres_admin` of the rig's cluster only. The upgrade of a cluster (phase 19) is a candidate **workload** of the chaos harness later (a failure during an upgrade is the kind of fault the roadmap's list does not yet have), and is not part of this phase. `kingres-cli` is unchanged (section 2).

## 21. Open points

### 21.1 Still open (for the owner, or for the start of the build)

The 16 questions of the phase are answered (the table at the top). What remains, none of it a reason to wait:

| Id | Open point | When it is settled |
|---|---|---|
| O1 | **The ceiling and the sum.** The ceiling of B6 (about 1,640 machine-hours) does not contain the Citus campaign (B3, about 100 machine-hours) or the targeted scenarios and switchover repetitions on both majors (C-d, about 200 machine-hours); the gap is about 300 machine-hours (18). The owner confirms a ceiling of about 1,940, or says which of those is cut | Before the campaign is planned |
| O2 | **The second major and the default.** C-d asks for the evidence per major; B6 pays the soak for one. Whether automatic failover may be recommended as on by default for the second major on its lower number of runs (a weaker bound, 12.9) | When the statement of the first major is written |
| O3 | **Which major is soaked first**, and the provider, machine type and price of the rental | When the campaign is planned |
| O4 | **The outside reviewer** of the baseline (P2): the name the owner chooses, and whether the review is paid; and whether the same reviewer also looks at the Citus configuration | Before the first publication |
| O5 | **Design rule (c) of 14.4**: that the owner's decision to publish is for a whole campaign and never a selection of its figures | When the owner reads this design |
| O6 | **Workloads for phases 21 to 24** (Kubernetes, backup and restore, clone and snapshot, live transfer): none is in this design, and phase 17 comes after them. Whether a workload or a chaos fault for any of them is added | When phase 17 starts |
| O7 | **The facts of section 3 and the items of 21.3** are those of the tree of 2026-11-29 and are re-checked against the code of the day the build starts | When phase 17 starts |

### 21.2 Decided here, with the reason, not asked

- **The harness lives in `kingres/bench/` and the control plane's Go module**: the repository layout allows new directories only below `kingres/`, and `internal` packages must be inside the module to reuse the cluster test helpers.
- **A baseline built from the same source and flags** (6.1): a distribution package measures the packaging.
- **TLS 1.3 and SCRAM on the baseline, including its replication and its Patroni and etcd traffic, and the same preloaded libraries on every system** (F5, F21): the product has no mode without them, and `pg_stat_statements` is loaded on every KingresDB instance.
- **The in-process chaos rig and the real rig are separate and have different valid claims** (12.1), because the hook is tests-only and must not be in a benchmarked package (F3).
- **No fault hook on the real rig**; operating-system faults only.
- **Safety of the developer's machine over any Tier 0 goal** (5.3): a hard budget in a size-limited file system, private installs only, no change to the network of the WSL machine, no host-wide fault, destructive scripts refuse by default. A fault that cannot meet this does not run on Tier 0.
- **Failover is classified by mechanism and the exit criterion counts only automatic failover decisions** (12.3, 12.9), because the code makes automatic failover a server-level decision with a floor of 30 s, a 5-minute cool-down and a cap.
- **The budget class of a run is computed from the observed history** (12.5), not from the schedule.
- **Results as files, no database, raw archives as release assets**: the project has no service to run and tags are for releases only.
- **A full campaign on the primary major; the sentinel set and the correctness chaos on both**: the product is one source for both majors (ADR 0023); the part that costs rig time and is skipped for the second major is the chaos soak, which is the cut named first in 18 and was asked as `P17-B6` (decided 2026-11-30: the soak is paid for one major).
- **Warm-up of phase 20 is off in phase 17 runs** (section 9).

### 21.3 Still marked as needing verification (and the check that settles each)

1. Whether the packages ship `pgbench` (F16): `dpkg -L` of the built package. Not needed for the harness.
2. Whether the WSL2 kernel allows a loop mount of a size-limited file system, a private network namespace with a virtual cable, and a tmpfs of the size needed (5.3): one trial session, step 3. Whether `iptables`, `tc` and `dmsetup` exist matters only for Tier 1 and is checked on the rig image.
3. Whether `kingresd` accepts `max_slot_wal_keep_size` and `log_rotation_size` through its override mechanism (5.3 rule 4): step 2.
4. The package's exact `configure` options, and where the baseline's source comes from (6.1): `kingres/packaging/build` and the build-options design; step 2.
5. Patroni, etcd and Citus versions, defaults, floors and the names of their settings (T1, T2, T6, 12.7): pinned and read from their documentation when the rig is built; step 6.
6. Which REST fields expose the term, the map version and the lease state to the topology monitor (13.3): the contract and one cluster; step 4.
7. The text of the log line of an abandoned switch attempt (10.2 item 5). The table `kingres.bucket_move` has only `started_at`, `updated_at` and `finished_at` (F20), so the 50 ms sampling of the phase is required, not optional.
8. Whether `kingresd` restarts a crashed instance and how fast (12.3, mechanism L): the `instance` package and one run; step 4.
9. The default of the automatic failover `timeoutSeconds` (12.3): the settings defaults in the control plane.
10. Whether prepared statements through the router have a penalty (8.0): the first S4 run; step 7.
11. Whether `pgbench -i -I g` works on a distributed `pgbench_accounts` (W2a): one trial; step 2.
12. Which counters the router and the distributed scan expose for the share of two-group transactions and the rows moved (W2b, 15.2): the source and `pg_stat_statements`; step 8.
13. The ledger variants and function arguments for W10 (8.2): the README at build time; step 13.
14. Whether `net/http/pprof` is reachable in `kingresd` on the rig (15.2): the source of `cmd/kingresd`.
15. Whether `build-deb.sh` globs `cmd/*` and would package `kingres-bench` (7.1): read the script; step 1.
16. Whether the results of `perf.sh` are recorded anywhere (F1): `git log -S` before the first columnar run.
17. Whether the guide has any wording on sequences across a failover (13.7): a search at build time.
18. That Go's `math/rand/v2` PCG stream is stable across Go versions (12.6): not needed for correctness.
19. libpq's `target_session_attrs` in the tree's documentation (P5): a grep of `libpq.sgml`.
20. Whether `pg_stat_wal` in the tree has a column for the bytes of full-page images, besides `wal_fpi` (the count, found at `system_views.sql` line 1198): a read of the view; step 9.
