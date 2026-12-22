<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The KingresDB and PostgreSQL + Patroni comparison: reproducibility package (issue 119)

This folder, with the scripts of `kingres/bench/` that it names, is everything an independent team needs to repeat a subset of the comparison on its own hardware, or the whole of it.

**The label of every figure.** Figures from the project's own runs carry this sentence, in the same line as the figure: *one developer machine, WSL2, not a production benchmark and not dedicated hardware.* They say how the systems compare on that one machine under the same conditions; they are not capacity claims. A rerun by another team is reported under its own machine description and is never merged into the project's table.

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

- **PostgreSQL settings:** one file, `systems/pg-common.conf` (`shared_buffers` 1536 MB, `effective_cache_size` 4608 MB, `synchronous_commit = on`, `fsync = on`, `full_page_writes = on`, `wal_level = logical`, `max_wal_size` 8 GB, TLS 1.3, SCRAM). S1 and S3 and S4 read it as a configuration file; S2 carries the same values in the Patroni DCS. Only `listen_addresses`, certificate paths and the Patroni parameters differ.
- **Hardware limits per container:** every server container has 6 GB of memory and 5 CPUs (`KGB_SERVER_MEM`, `KGB_SERVER_CPUS`); the client container has 3 GB and 6 CPUs; `KGB_PIN=1` pins them to disjoint CPU sets for the measured campaign. S2 has two data containers and S4 three, so **S4 is given more total CPU and memory than S2 and S1, by design** (three servers is what the product's cluster is); the report states it next to every comparison.
- **Security on the client path:** TLS 1.3 and SCRAM for S1, S2 and S4; S3 (a one-server KingresDB cluster) does not turn TLS on for its clients (a finding, `sslmode=prefer`), and the report says so beside every S3 figure.
- **The client:** one container, the same `kingres-bench wallet-run` binary or `pgbench` for every system, the same connection settings (`load_balance_hosts=random` over the three servers for S4, `target_session_attrs=read-write` over the nodes for S2; no proxy for either).

Stated per system (the assumptions the issue asks for; a reader must be able to see every one of them):

| | S1 | S2 | S3 | S4 |
|---|---|---|---|---|
| Replication | none | physical streaming, Patroni `synchronous_mode: true`, `synchronous_node_count: 1` (priority `FIRST 1`; with one standby it is the same as a quorum of one) | none | physical streaming per group, `synchronous_standby_names = ANY 1 (<the standbys>)` set by the control plane |
| Commit durability | `synchronous_commit = on`, local flush | `on`, the commit waits for the standby's flush | `on`, local flush (database durability `sync` with no standby) | `on`, the commit waits for the standby's flush (database durability `sync`) |
| Isolation | read committed (PostgreSQL default) in every system, the same statements | same | same | same; a transfer between two wallets of different groups is one distributed transaction (two-phase commit); SERIALIZABLE across groups is **not** used (it is an opt-in mode of 0.6.0 and not part of this comparison) |
| If the standby is lost | the instance is unaffected | Patroni **not strict**: it removes the lost standby from the synchronous list and keeps committing (the redundancy drops to one copy, and the report counts it) | n/a | the group keeps its synchronous requirement according to the product's rule (a commit of a group without its required standby waits; the run counts the errors) |
| Automatic failover | none | Patroni, the timer profile named in the cell (`defaults`: ttl 30, loop_wait 10, retry_timeout 10; `floor`: ttl 20, loop_wait 1, retry_timeout 3, the lowest values the validator of Patroni 4.1.5 accepts) | none | `autoFailover` on, `timeoutSeconds` 30 (the product's minimum) |
| Failure injected | container operations only (P1 to P4 below) | same | same | same |

**Capabilities with no equivalent in a baseline** (reported as "no equivalent", never as a zero): moving data between servers online (S1, S2 have no rebalance; to add capacity one would build a bigger primary or shard by hand), adding a server to the data path, distributed transactions across shards, and SERIALIZABLE across shards.

**Known asymmetries that favour one side** (the report repeats them): S2's failover timers can be set lower than S4's 30 s floor (a limit written in the product, not a measured safe minimum); S4 pays two-phase commit for the transfers that cross groups; S2 has one etcd container on the same machine (a confounder named by the design). The Patroni baseline configuration has not been reviewed by an outside expert yet (decision `P17-P2` of the design); until it is, a published comparison must say so.

## 3. The workloads (what is run)

All are open source in this folder's parent. `kingres-bench wallet-run` is the transfer workload.

- **W9, transfers with invariants** (the workload issue 119 asks for). `wallets` rows of balance 1000; each client issues transfers on an **open-loop** schedule (a fixed rate per client, or a closed loop with rate 0). One transfer is one transaction: two balance updates (lower id first) and one row in `transfers` with a **unique reference** (`seed-client-sequence`). A refused attempt (serialization failure, deadlock) or an attempt that ended without an answer (a lost connection, a timeout) is retried up to three times with the **same reference**; a retry that meets its own reference in the unique key counts as acknowledged, because the earlier attempt committed. After the load the whole data is read back and checked: no reference twice, every acknowledged transfer present and unchanged, no refused transfer present, nothing present that was never sent, **every wallet's balance equal to 1000 plus the sum of the transfers that touch it** (so two wrong balances that cancel in the total are caught), and the total. A transfer that ended without an answer and was never settled is counted as `unknown` and may be present or absent. Any violation makes the run exit 1 and the cell invalid for that system. The checks are unit-tested with mutants (a duplicate, a missing acknowledged row, a balance moved between two wallets with an unchanged total, a refused transfer that exists, a transfer never sent, a missing wallet): `go test ./internal/wallet`.
- **W10, rebalance under load** (the issue's own scenario; S4 only). Twelve buckets, three servers, the W9 load running the whole time. `weight`: the weight of server 1 is changed to 2 and a rebalance runs (4/4/4 buckets become 6/3/3). `addnode`: a fourth empty server joins and a rebalance runs; the join and the rebalance are cut apart in the figures (`join_cut_*`). Reported: acknowledged transfers a second, p50, p95 and p99 latency, retries and errors **before, during and after**, the longest time with no acknowledged transfer, the time until the rate is back, the duration of the change, the placement of the buckets before and after, and the W9 invariants on the final data.
- **W9 under failover** (S2 and S4). One fault from outside at a fixed time in a fresh system, with the same four faults as `failover.sh`: P1 `docker kill` of the primary's server (the server is started again 30 s later, the repair), P2 isolation from the network for 75 s, P3 `kill -9` of the postmaster, P4 `kill -STOP` of the control process (Patroni or `kingresd`) for 75 s. Reported: the same before, during and after figures, **the time to the first acknowledged transfer that started after the fault**, the longest gap, **the time to restored redundancy** (from the fault, and from the repair: the moment the system reports every node a running standby of its primary again, read once a second), and the W9 invariants.
- **W1 and W2a** (pgbench: single-key reads and writes, a routed tpcb-like transaction) as in the earlier plan, for the throughput and latency floor.

Latency is the time from the first attempt to the acknowledgement (retries included); `latency_p99_from_due` is measured from the time the open-loop schedule wanted the transfer to start, so a client that falls behind its schedule shows it (it is the figure to read when a system saturates).

## 4. Pinned versions and the machine

Everything that identifies a run is written, measured and not typed, into `label.txt` of the result directory by `rig/describe.sh` and `rig/describe-run.sh`: CPU model and threads, memory of the machine and of the virtual machine, swap, kernel, file system of the data, transparent huge pages, the Docker server and client versions, runtime and cgroup version, the build image (id, registry digests, creation time, labels), the versions of `postgres`, `pgbench` and `psql`, the etcd image (id and digest), the Patroni image id and its **complete `pip freeze`**, the hashes of `versions.lock`, `pg-common.conf` and of all scripts, the revision of the repository, the hash of the `kingres-bench` binary, the limits of the containers and the pin setting. A run whose label differs in any of these is a different rig for comparison purposes.

`systems/versions.lock` pins Patroni, psycopg and etcd; `systems/patroni-constraints.txt` pins every Python package of the Patroni image (the pilot found that unpinned transitive packages had moved since the lock was written). The images are referenced by the id of the image you hold, and the registry digests are printed; to repeat a run on the same bytes, pull `kingres/kingres@sha256:<digest of the label>` and `quay.io/coreos/etcd@sha256:<digest>`.

## 5. Rerunning on your hardware

You need Linux (or WSL2) with Docker, 24 GB of free memory for the full plan (8 GB is enough for the smoke profile), 60 GB of free disk, a Go toolchain (to build `kingres-bench`), and the repository at the revision named in the results. The scripts refuse to start a system without a go-ahead file: this is an accident guard of the project. Make your own: `echo "my rerun, <name>, <date>" > ~/.kingres-bench-go`.

```sh
# 1. build the harness (once) and take the image of the build under test
( cd kingres/control-plane && CGO_ENABLED=0 go build -o "$HOME/kingres-bench" ./cmd/kingres-bench )
docker pull kingres/kingres:0.5.6-pg18            # or the image whose digest the results name
export KGB_IMAGE=kingres/kingres:0.5.6-pg18 KGB_DATA=$HOME/kgb-data KINGRES_BENCH_BIN=$HOME/kingres-bench
# 2. build the Patroni image from it (needs the network; the pins are in systems/patroni-constraints.txt)
bash kingres/bench/systems/s2-patroni.sh build
# 3. the smoke profile (about 25 minutes): run it and compare with the expected results of section 6
PROOF=1 bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-smoke" kingres/bench/campaigns/smoke119.plan
# 4. the full plan (section 7), on a machine with nothing else running
bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-119" kingres/bench/campaigns/issue119.plan
```

`PROOF=1` is for a machine that is not exclusive: every repetition is marked invalid, so a smoke run can never be read as a result. Without it the orchestrator marks a repetition invalid when another process holds the load above 2, when memory is low, or when swap grows, and repeats it up to twice. The orchestrator can be stopped and started again: a repetition that has a result is not run again. `--only REGEX` runs the cells whose id matches (`wl__`, `fw__`, `rb__` prefixes; for example `--only 'wl__w9__s4'`).

Use `KGB_PIN=1` only on a machine with at least 24 hardware threads (the pins in `systems/common.sh` assume them); otherwise leave the scheduler free and say so.

## 6. The smoke profile and what it must show

`campaigns/smoke119.plan` runs W9 for 45 seconds on each of S1, S2, S3 and S4, one failover cell on S2 and one rebalance on S4 with 1,200 wallets. **Expected correctness result on every system, whatever the speed:** `check_violations 0`, `check_duplicate_refs 0`, `check_missing_acknowledged 0`, `check_wrong_balances 0`, `check_total_mismatch 0`, and `check_acknowledged` equal to the transfers sent minus the few `unknown` ones (zero without a fault). A fault cell may show `unknown` transfers and retries; the violations stay 0. The buckets of the W10 weight change go from 4/4/4 to 6/3/3. Speeds are not expected to match ours: the smoke profile validates the setup, not the performance. A violation, or a `ROWS-AFFECTED MISMATCH`, is a finding to report with the raw files.

## 7. The full campaign: command and duration

```sh
bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-119" kingres/bench/campaigns/issue119.plan
```

Expected duration on the developer machine: about 17 hours of exclusive machine time (part A 2.5 h, part B 3 h, part C 8 h because every failover cell builds a fresh system and waits for the redundancy to return, part D 1.5 h, bring-ups and repeated invalid cells the rest); `campaign-run.sh --dry-run` lists the cells. It needs the three heavy slots free of other work. Disk: about 40 GB of WSL file system at the peak, and 1 to 2 GB of results.

## 8. The result directory and how the tables are rebuilt

```
label.txt                                   machine and build description (section 4)
log.txt                                     the orchestrator's log (stderr)
cells/<workload>__<system>__<tag>/rep<k>/   one repetition (workload cells, rb and fw cells too)
    summary.tsv                             name <TAB> value <TAB> unit, one figure a line (the report reads this)
    meta.json                               {"valid":true|false,"reason":...,"load_before":...,"swap_kb_*":...}
    ops.jsonl                               W9: every transfer, raw: ref, client, from, to, amount, due_ns, invoke_ns, complete_ns, attempts, outcome, sqlstate, cause
    check.json                              W9: the invariant checks with up to 20 examples of any violation
    start.json, run.json, events.tsv        W9: the start of the clock, its end, and the named instants (wall clock, ns)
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

PILOT_SECTION

## 10. What is not claimed

No claim of absolute capacity, no claim that sharding is faster for any workload (W9 on S4 pays for distributed transactions), no result from a machine other than the one named, and no figure from a repetition marked invalid. The failure injection is container-level (a `docker kill` is not a power loss; the page cache survives), so the power-off row shows how fast the control plane reacts, not what a real power failure does to unflushed data. Every limit of the harness is in `kingres/docs/design/benchmark-chaos-phase17.md`.
