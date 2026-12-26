<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The KingresDB and PostgreSQL + Patroni comparison: reproducibility package (issue 119)

This folder, with the scripts of `kingres/bench/` that it names, is everything an independent team needs to repeat a subset of the comparison on its own hardware, or the whole of it.

**The label of every figure.** Figures from the project's own runs carry this sentence once at the top of every report, under the heading of every cell table (a short form: *one developer machine (WSL2), not dedicated hardware*), and in `label.txt` of the result directory: *one developer machine, WSL2, not a production benchmark and not dedicated hardware.* They say how the systems compare on that one machine under the same conditions; they are not capacity claims. A rerun by another team is reported under its own machine description and is never merged into the project's table.

Status of this package: the pipeline is built and was run once as a **pilot** (section 9); the pilot gives no result. The full campaign has not run when this file is written, so no figure exists.

## 1. What is compared

| Id | System | Copies of a row | Writes go to |
|---|---|---|---|
| S1 | One PostgreSQL 18 instance, no standby (the baseline) | 1 | the one server |
| S2 | PostgreSQL 18 with Patroni 4.1.5 and etcd 3.7.4, topology `2c`: one primary and **one synchronous standby**, etcd on its own container | 2 | the leader |
| S3 | One KingresDB server, tables distributed over the default shard map | 1 | the one server |
| S4 | KingresDB cluster of three servers, three shard groups, replica count 1, each group with one synchronous standby on a neighbour | 2 | three primaries |

The headline pair is **S2 against S4** (the same number of copies, the same number of server containers for data). S1 and S3 are the single-node floors. S4 spreads writes over three primaries and S2 sends all of them to one; that is what a sharded system is for, and the figures say what it is worth on this machine, not that it is "better".

The PostgreSQL of every system is **the PostgreSQL of the KingresDB release image** (same source, same flags, PostgreSQL 18.7), without any KingresDB extension in `shared_preload_libraries` for S1 and S2. The build under test for the pilot and the campaign is the **0.5.6 release image `kingres:0.5.6-pg18`** (the sources of 0.6.0 add no change to the server code that the comparison touches; `rig/describe-run.sh` records the image id and digest of every run).

## 2. What is held equal, and what is stated as different

Held equal (all in `systems/` and read by the scripts; the hash of each file is in the label of a run):

- **PostgreSQL settings:** one file, `systems/pg-common.conf` (`shared_buffers` 1536 MB, `effective_cache_size` 4608 MB, `synchronous_commit = on`, `fsync = on`, `full_page_writes = on`, `wal_level = logical`, `max_wal_size` 8 GB, TLS 1.3, SCRAM). S1 reads it as a configuration file and S2 carries the same values in the Patroni DCS. **S3 and S4 get the same values through the product's own configuration path** at cluster setup, as an operator would (`POST /config/changes/preview`, `POST /config/changes` at the cluster level, `POST /config/restarts`; `kingres-cli config apply` is the same path); what the product refuses or manages is left out and its own text is kept in `settings/config-refused.tsv` of the cell. The scope of the check is **the keys of `pg-common.conf` on every instance the system has, read once after set-up** (S1 over its socket, S2 every node, S3 and S4 every instance of the shard catalog `kingres.node`: the primaries and the standbys, a standby being the instance that becomes primary after a failover); other settings are recorded in `settings-*.tsv` but not compared between the systems, and a listed difference must also match the value (a pattern) it explains. The smoke read-out after that equalled the file on every primary instance except `shared_preload_libraries`, which the product requires to hold its own libraries (listed with that reason). Nothing is therefore assumed to be equal: `systems/settings-check.sh` reads `pg_settings` of every instance of every system after it started (plus `pg_db_role_setting` and `pg_stat_replication`), stores the rows in `settings/` of the cell, compares every setting of the file with the instance, and **stops the cell** on a difference that `systems/settings-differences.txt` does not list with its reason. The listed differences are written to `settings/settings-differences.txt` of the cell and belong in any report. Durability is read in the same way (`fsync`, `synchronous_commit`, `full_page_writes`, `synchronous_standby_names` are printed for every instance).
- **Hardware limits per container:** every server container has 6 GB of memory and 5 CPUs (`KGB_SERVER_MEM`, `KGB_SERVER_CPUS`); the client container has 3 GB and 6 CPUs; `KGB_PIN=1` pins them to disjoint CPU sets for the measured campaign. S2 has two data containers and S4 three, so **S4 is given more total CPU and memory than S2 and S1, by design** (three servers is what the product's cluster is); the report states it next to every comparison.
- **Security on the client path:** TLS 1.3 and SCRAM for S1, S2 and S4; S3 (a one-server KingresDB cluster) does not turn TLS on for its clients (a finding, `sslmode=prefer`), and the report says so beside every S3 figure.
- **The client:** one container, the same `kingres-bench wallet-run` binary or `pgbench` for every system, the same connection settings (`load_balance_hosts=random` over the three servers for S4, `target_session_attrs=read-write` over the nodes for S2; no proxy for either).

Stated per system (the assumptions the issue asks for; a reader must be able to see every one of them):

| | S1 | S2 | S3 | S4 |
|---|---|---|---|---|
| Replication | none | physical streaming, Patroni `synchronous_mode: true`, `synchronous_node_count: 1` (priority `FIRST 1`; with one standby it is the same as a quorum of one) | none | physical streaming per group, `synchronous_standby_names = ANY 1 (<the standbys>)` set by the control plane |
| Commit durability | `synchronous_commit = on`, local flush | `on`, the commit waits for the standby's flush | as read from the instance (`settings/`), local flush | as read from the instance (`settings/`); the commit waits for the standby's flush while it streams |
| Isolation | read committed (PostgreSQL default) in every system, the same statements | same | same | same; a transfer between two wallets of different groups is one distributed transaction (two-phase commit); SERIALIZABLE across groups is **not** used (it is an opt-in mode of 0.6.0 and not part of this comparison) |
| If the standby is lost | the instance is unaffected | Patroni **not strict**: it removes the lost standby from the synchronous list and keeps committing (the redundancy drops to one copy, and the report counts it) | n/a | the group keeps the last streaming standby in `synchronous_standby_names` for the **grace of 30 s** (`standby-sync-grace`, design F4; `internal/standby/syncnames.go`), so a commit of that group waits for up to 30 s, and then the group stops waiting and commits with one copy; Patroni removes the lost standby at once |
| Automatic failover | none | Patroni, the timer profile named in the cell (`defaults`: ttl 30, loop_wait 10, retry_timeout 10; `floor`: ttl 20, loop_wait 1, retry_timeout 3, the lowest values the validator of Patroni 4.1.5 accepts) | none | `autoFailover` on, `timeoutSeconds` 30 (the product's minimum) |
| Failure injected | container operations only (P1 to P4 below) | same | same | same |

**Capabilities with no equivalent in a baseline** (reported as "no equivalent", never as a zero): moving data between servers online (S1, S2 have no rebalance; to add capacity one would build a bigger primary or shard by hand), adding a server to the data path, distributed transactions across shards, and SERIALIZABLE across shards.

**Known asymmetries that favour one side** (the report repeats them): S2's failover timers can be set lower than S4's 30 s floor (a limit written in the product, not a measured safe minimum); S4 pays two-phase commit for the transfers that cross groups; S2 has one etcd container on the same machine (a confounder named by the design). The Patroni baseline configuration has not been reviewed by an outside expert yet (decision `P17-P2` of the design); until it is, a published comparison must say so.

## 3. The workloads (what is run)

All are open source in this folder's parent. `kingres-bench wallet-run` is the transfer workload.

- **W9, transfers with invariants** (the workload issue 119 asks for). `wallets` rows of balance 1000; each client issues transfers at a fixed rate per client (or as fast as it can with rate 0) with **one transfer in flight per client**: a client that waits for a slow or blocked transfer starts the next one late (a closed loop per client, paced by a schedule, not an open loop; `latency_p99_from_due` counts the lateness). A partial outage therefore slows every client that meets the affected part, and the figures of a one-third outage (S4) are not those of an open-loop load. One transfer is one transaction: two balance updates (lower id first) and one row in `transfers` with a **unique reference** (`runid-client-sequence`). A refused attempt (serialization failure, deadlock) or an attempt that ended without an answer (a lost connection, a timeout) is retried up to three times with the **same reference**; a retry that meets its own reference in the unique key counts as acknowledged, because the earlier attempt committed. After the load the whole data is read back and checked: no reference twice, every acknowledged transfer present and unchanged, no refused transfer present, nothing present that was never sent, **every wallet's balance equal to 1000 plus the sum of the transfers that touch it** (so two wrong balances that cancel in the total are caught), and the total. A transfer that ended without an answer and was never settled is counted as `unknown` and may be present or absent. Any violation makes the run exit 1 and the cell invalid for that system. The checks are unit-tested with mutants (a duplicate, a missing acknowledged row, a balance moved between two wallets with an unchanged total, a refused transfer that exists, a transfer never sent, a missing wallet): `go test ./internal/wallet`.
- **W10, rebalance under load** (the issue's own scenario; S4 only). Twelve buckets, three servers, the W9 load running the whole time. `weight`: the weight of server 1 is changed to 2 and a rebalance runs (4/4/4 buckets become 6/3/3). `addnode`: a fourth empty server joins and a rebalance runs; the join and the rebalance are cut apart in the figures (`join_cut_*`). Reported: acknowledged transfers a second, p50, p95 and p99 latency, retries and errors **before, during and after**, the longest time with no acknowledged transfer, the time until the rate is back, the duration of the change, the placement of the buckets before and after, and the W9 invariants on the final data.
- **W9 under failover** (S2 and S4). One fault from outside at a fixed time in a fresh system, with the same four faults as `failover.sh`: P1 `docker kill` of the primary's server, P2 isolation from the network, P3 `kill -9` of the postmaster, P4 `kill -STOP` of the control process (Patroni or `kingresd`). **The victim stays down until another node is seen as the primary** (S2: another node's Patroni reports the leader role; S4: the shard catalog `kingres.node`, which the routing of the clients uses, names another primary for the victim's group) plus 10 s, or at most `--max-down` 120 s, far above the slowest detection of either system, so that a restart in place cannot pass for a failover; P3 is repaired by the control process itself and no promotion is expected. The cell records who was primary before and after (`primary.txt`, `cell.json`), the events `fault`, `promoted` and `repair`, and reports `failover_observed` (0: no other node became primary before the repair, so the cell measured a restart) and `promoted_after_fault`. Reported: the same before, during and after figures; the system-wide gap (`longest_gap_without_ok`, `first_ok_after_longest_gap`), which for S4 (one group of three) is **the gap of the whole system and stays short while one third of the wallets is unavailable**; so, for a partial outage, `disturbed_first`, `disturbed_until` (the last transfer that failed, was unknown or needed a retry), `disturbed_transfers`, `disturbed_failed`, `disturbed_unknown`, `disturbed_wallets` (the source wallets that felt it) and `disturbed_share`, and `rate_recovered_after` (half of the rate before) and `rate90_recovered_after` (90 percent of it). The disturbed figures are taken from the transfers themselves and do not depend on the placement of the buckets; a per-group reading from the bucket map was not built; **the time to restored redundancy** (from the fault, and from the repair: the moment the system reports every node a running standby of its primary again, read once a second; the probe is of the same kind on both systems: S2, every node's Patroni answers from inside its container, one leader, every other node a running replica, a synchronous standby named in the cluster record read from the first node that answers; S4, every server container healthy and still on the benchmark network, and the control plane's record of every standby `ready`, read through the first running server; neither is tied to node 1 or server 1; the probe is a record of the system's own view, not a replication read from the primary, and it was checked in the smoke cells of the review (P1 only), not yet for P2 and P4), and the W9 invariants.
- **W1 and W2a** (pgbench: single-key reads and writes, a routed tpcb-like transaction) as in the earlier plan, for the throughput and latency floor.

Latency is the time from the first attempt to the acknowledgement (retries included); `latency_p99_from_due` is measured from the time the open-loop schedule wanted the transfer to start, so a client that falls behind its schedule shows it (it is the figure to read when a system saturates).

## 4. Pinned versions and the machine

Everything that identifies a run is written, measured and not typed, into `label.txt` of the result directory by `rig/describe.sh` and `rig/describe-run.sh`: CPU model and threads, memory of the machine and of the virtual machine, swap, kernel, file system of the data, transparent huge pages, the Docker server and client versions, runtime and cgroup version, the build image (id, registry digests, creation time, labels), the versions of `postgres`, `pgbench` and `psql`, the etcd image (id and digest), the Patroni image id and its **complete `pip freeze`**, the hashes of `versions.lock`, `pg-common.conf` and of all scripts, the revision of the repository, the hash of the `kingres-bench` binary, the limits of the containers and the pin setting. A run whose label differs in any of these is a different rig for comparison purposes.

`systems/versions.lock` pins Patroni, psycopg and etcd; `systems/patroni-constraints.txt` pins every Python package of the Patroni image (the pilot found that unpinned transitive packages had moved since the lock was written). The images are referenced by the id of the image you hold, and the registry digests are printed; to repeat a run on the same bytes, pull `kingres/kingres@sha256:<digest of the label>` and `quay.io/coreos/etcd@sha256:<digest>`.

## 5. Rerunning on your hardware

You need Linux (or WSL2) with Docker, `jq`, 24 GB of free memory for the full plan (8 GB is enough for the smoke profile), 60 GB of free disk, a Go toolchain (to build `kingres-bench`), and the repository at the revision named in the results. The scripts refuse to start a system without a go-ahead file: this is an accident guard of the project. Make your own: `echo "my rerun, <name>, <date>" > ~/.kingres-bench-go`.

```sh
# 1. build the harness (once) and take the image of the build under test
( cd kingres/control-plane && CGO_ENABLED=0 go build -o "$HOME/kingres-bench" ./cmd/kingres-bench )
docker pull kingres/kingres:0.5.6-pg18            # or the image whose digest the results name
export KGB_IMAGE=kingres/kingres:0.5.6-pg18 KGB_DATA=$HOME/kgb-data KINGRES_BENCH_BIN=$HOME/kingres-bench
# 2. build the Patroni image from it (needs the network; the pins are in systems/patroni-constraints.txt)
bash kingres/bench/systems/s2-patroni.sh build
# 3. the smoke profile (about 30 minutes): run it and compare with the expected results of section 6
PROOF=1 bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-smoke" kingres/bench/campaigns/smoke119.plan
# 4. the full plan (section 7), on a machine with nothing else running
bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-119" kingres/bench/campaigns/issue119.plan
```

`PROOF=1` is for a machine that is not exclusive: every repetition is marked invalid, so a smoke run can never be read as a result. Without it the orchestrator marks a repetition invalid when another process holds the load above 2, when memory is low, or when swap grows, and repeats it up to twice. The orchestrator can be stopped and started again: a repetition that has a result is not run again. `--only REGEX` runs the cells whose id matches (`wl__`, `fw__`, `rb__` prefixes; for example `--only 'wl__w9__s4'`).

Use `KGB_PIN=1` only on a machine with at least 24 hardware threads (the pins in `systems/common.sh` assume them); otherwise leave the scheduler free and say so.

**Same kernel.** The events are read from `/proc/uptime` of the shell that runs the scripts, the load reads `/proc/uptime` inside the client container: one clock only when the Docker daemon runs in the same kernel as that shell (Docker Engine in the same Linux host or WSL2 distribution). Docker Desktop's own virtual machine, a remote Docker context or an lxcfs-virtualised uptime break it. A cell starts with `kgb_clock_check` (a difference above 0.5 s stops it), `wallet-run` stops when `/proc/uptime` cannot be read, and `wallet-report` refuses a run without `start_uptime_ns` or an event more than 60 s outside the run. The resolution is 10 ms (the file has centiseconds) and the file is CLOCK_BOOTTIME while the load measures with CLOCK_MONOTONIC: equal unless the machine is suspended.

**Tools and variables.** The scripts need `bash`, `docker` (cgroup v2), `curl`, `openssl`, `awk`, `sed` and `grep`; `psql` is used inside the client and server images only. `KINGRES_BENCH_BIN` is the path of the built binary (the orchestrator exports it as `KGB_BENCH_BIN` for the scripts). The label records the repository revision with `git`; when the tree is not a git checkout set `KGB_REPO_REVISION`. A locally built image has no registry digest: the label then says so, and a published run must name the digest of the image it pulled (`docker image inspect --format '{{index .RepoDigests 0}}'`) in its notes. The memory (24 GB) and the durations (about 30 minutes for the smoke profile) are estimates from the machine of the pilot.

**Reading a result directory.** `label.txt` is the machine and build description. A repetition is valid only with a `meta.json` that says `"valid":true`; a repetition without `meta.json`, a directory `rep<k>-failed<n>` or `rep<k>-invalid<n>`, and any repetition whose summary reports `check_violations` above 0 (or a duplicate, a missing acknowledged transfer, a wrong balance, a total mismatch or a failed read-back) is invalid: `campaign-report` lists it first, with the examples of `check.json`, and never takes a median of it. A repetition whose run fails for a reason that is not an invariant (the system did not come up, a step timed out) is rerun up to three times and the failed ones stay as evidence; **a repetition with a violation of an invariant is never rerun**: it is kept as a finding with its `check.json`, it stops that cell, and the cell heading says how many repetitions had violations. `meta.json` carries a machine-readable `kind` (`violation` or `failure`) that the report lists first; a gate before a cell (the system does not come up, the settings or the clock check fails) makes that cell invalid and the campaign goes on with the next one. A repetition that is valid but whose first read-back saw a violation that the second read did not is listed in the findings too. The table of a cell looks like this:

```
### s4, max (3 valid repetition(s), 0 invalid)
_One developer machine (WSL2), not dedicated hardware: ..._
| figure | median | min | max | unit |
| tps | 212.4 | 205.1 | 219.8 | tx/s |
| check_violations | 0 | 0 | 0 | findings |   (the median column of a check figure is the maximum)
```

## 6. The smoke profile and what it must show

`campaigns/smoke119.plan` runs W9 for 45 seconds on each of S1, S2, S3 and S4, one failover cell on S2 and one rebalance on S4 with 1,200 wallets. **Expected correctness result on every system, whatever the speed:** `check_violations 0`, `check_duplicate_refs 0`, `check_missing_acknowledged 0`, `check_wrong_balances 0`, `check_total_mismatch 0`, and `check_acknowledged` equal to the transfers sent minus the few `unknown` ones (zero without a fault). A fault cell may show `unknown` transfers and retries; the violations stay 0. The buckets of the W10 weight change go from 4/4/4 to 6/3/3. Speeds are not expected to match ours: the smoke profile validates the setup, not the performance. A violation, or a `ROWS-AFFECTED MISMATCH`, is a finding to report with the raw files.

## 7. The full campaign: command and duration

```sh
bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-119" kingres/bench/campaigns/issue119.plan
```

Expected duration on the developer machine (an estimate from the pilot, not a measurement of the full campaign; the failover cells now hold the victim down until a promotion is seen, about 1 to 2 minutes longer each): about 13 hours of exclusive machine time (part A 2.4 h, part B 3.5 h, part C 5 h because every failover cell builds a fresh system and waits for the redundancy to return, part D 2 h), and at most about 18 hours if the redundancy waits (15 minutes each) and failing rebalances run to their limits, plus repeated invalid cells; `campaign-run.sh --dry-run` lists the cells. It needs the three heavy slots free of other work. Disk: about 40 GB of WSL file system at the peak, and 1 to 2 GB of results.

## 8. The result directory and how the tables are rebuilt

```
label.txt                                   machine and build description (section 4)
log.txt                                     the orchestrator's log (stderr)
cells/<workload>__<system>__<tag>/rep<k>/   one repetition (workload cells, rb and fw cells too)
    summary.tsv                             name <TAB> value <TAB> unit, one figure a line (the report reads this)
    meta.json                               {"valid":true|false,"reason":...,"load_before":...,"swap_kb_*":...}
    ops.jsonl                               W9: every transfer, raw: ref, client, from, to, amount, due_ns, invoke_ns, complete_ns, attempts, outcome, sqlstate, cause
    check.json                              W9: the invariant checks with up to 20 examples of any violation
    start.json, run.json, events.tsv        W9: the start of the clock (`start_uptime_ns`), its end, and the named instants (/proc/uptime of the shell, ns, 10 ms resolution)
    primary.txt, settings/                  fw: the primary before and after; every cell: pg_settings, role settings, replication state and the differences from pg-common.conf
    report.json, summary-phases*.tsv        W9: the windows before, during and after, and the recovery
    placement-before.tsv, placement-after.tsv   W10: buckets per group
    w1.* (pgbench output, per-transaction logs)  the pgbench workloads
    rep<k>.log                              the stdout/stderr of the cell script
report.md                                   the draft report, written at the end
```

Rebuild the tables from the raw files without rerunning anything:

```sh
"$HOME/kingres-bench" campaign-report -dir "$HOME/kgb-119" > report.md        # every table, medians, minima and maxima over the valid repetitions
"$HOME/kingres-bench" wallet-report -dir cells/w10__s4__weight/rep1 -events cells/w10__s4__weight/rep1/events.tsv -begin change_begin -end change_end   # the windows of one repetition from its ops.jsonl
```

The invariant check itself needs the database rows and is not recomputed from `ops.jsonl`; its result and examples are in `check.json`.

## 9. The pilot

The pilot ran on 2026-12-22 on the machine that will run the campaign, with other agents' work present (so every repetition was marked invalid by `PROOF=1`, by construction), in one heavy slot, from the image `kingres:0.5.6-pg18` (`78f5ef3cbe51`, PostgreSQL 18.7), one repetition per cell, 45 to 240 seconds of load. **It gives no figure and none of its numbers may be quoted.** What it proved and found:

| Cell | What the pilot showed (pipeline, not performance) |
|---|---|
| W9 on S1, S2, S3, S4 (45 s) | the load, the read-back and the checks run on every system; **0 violations on all four**; S4 with 8 clients at 20 transfers a second each could not keep the schedule (about 50 transfers a second carried, p50 about 150 ms, from the cost of a distributed transaction), so the steady-state cells of the plan use 3 transfers a second for each of 16 clients (48 in all) |
| W9 failover, S2, P1 (kill of the primary's server, started again 20 s later) | outage about 21 s, redundancy lost 2 s after the fault and restored 12 s after the repair; 0 violations; some transfers `unknown` (the lost answers), each settled by its unique reference |
| W9 failover, S4, P1 | outage and recovery measured, redundancy restored 8 s after the repair, 0 violations |
| W10, S4, weight 2:1:1 (12 buckets, one writer, as in the issue) | rebalance done, buckets 4/4/4 became 6/3/3, no transfer failed, 0 violations |
| W10, S4, weight 2:1:1 (16 clients, 48 transfers a second) | rebalance done, 6/3/3, no transfer failed, longest time without an acknowledged transfer 0.2 s, 0 violations |

What the pilot **found in the tooling** (fixed before the campaign; each is in ADR 0090 and in the design note of 2026-12-22):

1. A cell that stopped early left its load running in the shared client container, and the load wrote into the next cluster; the invariant checks reported thousands of transfers nobody had sent in it. This is also the evidence that the checks bite. Every cell now stops such loads at its start and at its end, and every reference carries a run id.
2. The wall clock of the WSL2 machine ran 5 percent fast against the monotonic clock (30 s of `sleep` took 31.5 s), so an event stamped with the wall clock lay 2.9 s from the load's own times 44 s into a run. Events are read from `/proc/uptime`. The older scripts `failover.sh` and `w7-move.sh` still use the wall clock; `campaign-run.sh` **refuses** the plan kinds `fo` and `mv` that call them until they read `/proc/uptime`.
3. S2 served the certificate of node 1 from every node, so after a failover the old primary came back as a replica that never attached. S2 now serves one certificate that names every node.
4. Two Python packages of the Patroni image had moved since `versions.lock` froze them; the image is now installed under `systems/patroni-constraints.txt`.
5. A figure "time to the first acknowledged transfer after the fault" was met by transfers that were in flight when the fault came; the report now gives the time to the acknowledged transfer that ends the longest gap (`first_ok_after_longest_gap`).

An unplanned observation about the product, not changed: in a run in which a stale load added to the cell's own, about 210 cross-group transfers a second ran during a rebalance, and the bucket moves failed and were tried again (about 80 seconds a try) until the task failed after about 8 minutes; with the cell's own 48 a second, and with one writer, the same weight change succeeded. The cause was not diagnosed; the plan has a deliberate high-load cell (`weight-hi`) to measure it, and a failed rebalance is recorded as a result (`rebalance_state_is_done 0`).

**Not yet run:** the `addnode` cell to its end with a successful rebalance, W9 on S1 to S4 at the sizes of the plan (100,000 wallets, 300 s), the pgbench cells W1 and W2a of part B on this build, the failover faults P2, P3 and P4, and S2 at the `defaults` profile after the certificate fix. The smoke profile covers the first four of these in a short form.

**After the independent review of 2026-12-22** the following were changed and are not yet run on a cluster except where stated in the notes of the pilot: the verdict of a repetition (invalid on any violation, failure or missing `meta.json`), the settings check, the failover cells (victim held down until a promotion, primary before and after, disturbed-transfer figures), the single-snapshot read-back (and a second read after a pause on S3 and S4, both counts reported), the monotonic-clock guards, the comparable readiness probes (the cluster's own record read from the first running node, the containers' membership of the network, never tied to server 1 or node 1), and the refusal of `fo` and `mv` plan lines.

**Smoke of the review fixes** (2026-12-22, `PROOF=1`, so marked invalid by construction, one heavy slot, image `kingres:0.5.6-pg18`, 8 clients at 6 transfers a second each, `campaigns/smoke119fw.plan`): *S2, P1, floor profile:* Patroni of node 2 became the leader 21.4 s after the fault (primary 1 to 2), the victim was started again 5 s after that, redundancy was restored 17.2 s after the repair, 0 violations, 8 unknown transfers, the settings of both nodes equal `pg-common.conf`. *S4, P1, 30 s timeout:* the shard catalog named another primary for the victim's group (`kgb-k2:5432` to `kgb-k3:6432`) 41.3 s after the fault, before the repair at 46.4 s; the system-wide longest gap was 5.9 s while the disturbed transfers lasted until 60.9 s after the fault (158 unknown transfers over 160 wallets) and the rate was back to 90 percent only after 176 s: this is the difference between the system-wide gap and the affected part that the review asked for. 0 violations. S4's settings differ from the file in the ten places listed in `systems/settings-differences.txt` (the product's own `work_mem` 4 MB and `max_wal_size` 1 GB among them; `shared_buffers`, `fsync`, `synchronous_commit` and `wal_level` are equal). The first S4 smoke showed that the failover **report** of the control plane is written when the failover task ends, about 70 s after the group served again, so the promotion is read from the shard catalog instead. **Not run:** the settings read-out of S1 and S3, the readiness probes under P2 and P4, S4 P2 to P4 and S2 P2 to P4 with the new hold-down, and the second read after a pause on S3/S4 with a real violation (it is exercised only by the unit tests of the report).

**`promoted` is not the same instant on the two systems.** On S2 it is the moment another node's Patroni reports the leader role (PostgreSQL promoted); on S4 it is the moment the shard catalog names another primary for the victim's group (what the routing of the clients follows); S4 also records `failover_report` (the control plane's report, written when the failover task ends, later). Do not subtract `promoted_after_fault` between the systems. The resolution of both is about 1 s. `failover_observed` is reported as the minimum over the repetitions (a cell with one restart in place shows 0), and P3 is expected to show 0. `disturbed_until` is the last disturbed transfer of the run and one stray retry moves it; `disturbed_until_above_noise` counts only seconds with more than twice the retries per second of the window before the event (`before_disturbed_per_s`), and `rate90_recovered_after` must be read with `before_share_seconds_below_90`, the share of seconds below 90 percent in the window before the event. `ops.jsonl` of every cell is kept.

**Error counts are not comparable.** A system that fails fast (S2 refusing a dial: `failed`) and one that fails slowly (S4 waiting out a timeout: `unknown`) differ in failure mode, not in score; `failed` and `unknown` are reported separately and latency percentiles are over acknowledged transfers only.

## 10. What is not claimed

No claim of absolute capacity, no claim that sharding is faster for any workload (W9 on S4 pays for distributed transactions), no result from a machine other than the one named, and no figure from a repetition marked invalid. The failure injection is container-level (a `docker kill` is not a power loss; the page cache survives), so the power-off row shows how fast the control plane reacts, not what a real power failure does to unflushed data. Every limit of the harness is in `kingres/docs/design/benchmark-chaos-phase17.md`.

**Smoke of the second review** (2026-12-22, `PROOF=1`, so marked invalid by construction, one heavy slot, image `kingres:0.5.6-pg18`, 8 clients at 6 transfers a second each). All figures below are what the cells reported, not a result.
- *S1, W9, 45 s:* the settings read-out over the socket passed; 0 violations.
- *S2, P2 (isolation), floor profile:* Patroni of node 2 became the leader 21.6 s after the fault (primary 1 to 2), 0 violations, 8 unknown transfers; redundancy restored 10.5 s after the repair.
- *S2, P3 (`kill -9` of the postmaster):* no promotion (`failover_observed 0`, as expected for P3), 0 violations.
- *S2, P4 (`kill -STOP` of Patroni on the primary):* **an invariant violation, kept as a finding and not rerun**: 8 acknowledged transfers (one per client) were missing after the repair (`check_missing_acknowledged 8`, `check_first_read_violations 8`, total correct, 0 unknown). Patroni of node 2 became the leader 24.6 s after the fault. The old primary's postmaster kept running while its Patroni was stopped, and its acknowledgements were lost when it was rewound; whether this is an expected property of Patroni's non-strict synchronous mode with a stopped agent is for the project to decide before the campaign. The raw files are in the cell's `rep1-failed1` directory (`check.json`, `ops.jsonl`).
- *S4 (3 servers, 30 s timeout), after `apply_common`, standbys read:* the settings check passed on primaries and standbys. *P2:* **no promotion was seen within the 100 s hold-down**; the group's standby became primary 101.4 s after the fault, one second after the repair (`repair_before_promotion 1`, so the cell is a failover only by the definition of the report, not an observed one before the repair); 0 violations, 251 unknown transfers. *P3:* no failover, redundancy never degraded, 0 violations. *P4:* the shard catalog named another primary 43.0 s after the fault, before the repair; redundancy was restored 137.9 s after the repair; 0 violations. The failover report was 0 before the fault in every cell and 1 after P2 and P4.
- *rb (W10, `weight-1w`):* 433 transfers, 0 violations.
- Two set-up faults were found and fixed by the smoke itself: the first `POST /config/changes` can answer 409 `operation_in_progress` right after the cluster is whole (the set-up now waits for it up to 5 minutes), and the clock check could stop a cell when `docker exec` was slow under load (it now compares the container's reading with the interval between two readings of the shell). Both stopped one cell attempt, which was repeated as a set-up failure; no repetition with a violation was repeated.
- **Not run:** S3 (not part of this smoke), the full campaign, and more than one repetition of any cell.

**Label that goes with S2 P4 (owner's decision of 2026-12-22).** The result of the fault P4 on S2 is published only with this text beside it and it is repeated in the rerun guide: *Patroni ran without a watchdog because WSL2 has none. Patroni's documentation says a watchdog is needed to prevent this loss. This result says nothing about Patroni with a watchdog.* The text is generated by `kingres-bench campaign-report` (constant `patroniP4Label`) under every S2 P4 cell and in the findings that name it, so a table cannot be written without it; a test keeps it there. On a machine that has a watchdog (`/dev/watchdog`, softdog loaded as root, `watchdog: mode: required` in the Patroni configuration), a rerun is a different measurement and the label must then be changed with the configuration, in the same commit.

**P2 reconnects with the old address.** The fault P2 (isolation) ends with `docker network connect --ip <the address recorded before the fault>`. A plain `network connect` gives the container a new address, which makes the cell a partition plus an address change (KingresDB's managed access rules refuse a server that comes back under another address). `kgb_reconnect` in `systems/common.sh` records nothing itself: the scripts read the address with `kgb_ip_of` before the fault and the reconnect fails the cell loudly if it fails or the container comes back with another address. **Every P2 figure measured before this change (the smoke cells of the second review: S2 P2 redundancy, S4 P2 promotion and redundancy figures) is invalid and must not be quoted.**
