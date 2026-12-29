<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The KingresDB and PostgreSQL + Patroni comparison: reproducibility package (issue 119)

This folder, with the scripts of `kingres/bench/` that it names, is a tool that anybody can run to compare KingresDB with PostgreSQL and PostgreSQL with Patroni on their own hardware: a short smoke profile that checks the setup, and a full plan.

**The KingresDB project has published no figures of this comparison.** Nothing in this repository says which system is faster or fails over better. Run it on your own hardware, and report what you find as described in section 10.

**The label of every figure.** `campaign-run.sh` writes a label for the machine it runs on into `label.txt` of the result directory, and `campaign-report` prints it at the top of the report and under the heading of every table: **one developer machine, WSL2, not a production benchmark** under WSL2, **one machine, Linux (not WSL2), not a production benchmark** on Linux. The figures say how the systems compare on that one machine under the same conditions; they are not capacity claims. Keep the label with any figure you quote.

## Run it yourself

**You need:** x86-64 Linux, or WSL2 with Docker Engine inside the same distribution (Docker Desktop's virtual machine does not work: section 5); Docker with cgroup v2, run by your user without `sudo`; `bash`, `git`, `curl`, `openssl`, `jq`, `awk`; Go 1.27.5 or newer (`kingres/control-plane/go.mod`); network access for the image builds. For the smoke profile 8 GB of free memory and some tens of GB of free disk (under WSL2 also 30 GB free on C:). The default CPU pins need 24 CPUs.

```sh
git clone --depth 1 --branch kingres-0.6.0-pg18 https://github.com/KingresDB/Kingres.git && cd Kingres
( cd kingres/control-plane && CGO_ENABLED=0 go build -o "$HOME/kingres-bench" ./cmd/kingres-bench )
export KGB_IMAGE=kingres/kingres:0.6.0-pg18 KGB_DATA="$HOME/kgb-data" KINGRES_BENCH_BIN="$HOME/kingres-bench"
docker pull "$KGB_IMAGE"
bash kingres/bench/systems/s2-patroni.sh build      # the Patroni image, built from the KingresDB image
echo "smoke run, <your name>, <date>" > ~/.kingres-bench-go   # an accident guard: no script starts a system without this file
[ "$(nproc)" -ge 24 ] || export KGB_PIN=0           # fewer than 24 CPUs: no CPU pins (say so beside any figure)
PROOF=1 bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-smoke" kingres/bench/campaigns/smoke119.plan
```

**How long:** about 15 minutes after the images are there on one 24-CPU machine; allow 30 to 40 on a smaller one (an estimate).

**What a correct result looks like.** The command ends with `draft report: .../report.md`. Then:

```sh
cd "$HOME/kgb-smoke/cells"
ls -d */rep1*       # six directories (S1 to S4 with the load, one failover on S2, one rebalance on S4), each named rep1: a rep1-failed<n> is a fault
grep -E '^check_(violations|duplicate_refs|missing_acknowledged|wrong_balances|total_mismatch)[[:space:]]' */rep1*/summary.tsv   # 30 lines, every value 0
grep '^rebalance_state_is_done' w10__s4__weight/rep1/summary.tsv     # 1
cat w10__s4__weight/rep1/placement-after.tsv                         # buckets per group: 6, 3, 3 (before: 4, 4, 4)
```

`report.md` shows **no figures** after a `PROOF=1` run: it marks every repetition invalid, so that a smoke run cannot be read as a result. Speeds are not part of what "correct" means. A violation is a finding about a system or about the tool: please report it (section 10).

**Then the full plan** (about 15 hours on a machine that runs nothing else, 24 GB of free memory, about 40 GB of disk at the peak; section 7):

```sh
bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-119" kingres/bench/campaigns/issue119.plan
```

## 1. What is compared

| Id | System | Copies of a row | Writes go to |
|---|---|---|---|
| S1 | One PostgreSQL 18 instance, no standby (the baseline) | 1 | the one server |
| S2 | PostgreSQL 18 with Patroni 4.1.5 and etcd 3.7.4, topology `2c`: one primary and **one synchronous standby**, etcd on its own container | 2 | the leader |
| S3 | One KingresDB server, tables distributed over the default shard map | 1 | the one server |
| S4 | KingresDB cluster of three servers, three shard groups, replica count 1, each group with one synchronous standby on a neighbour | 2 | three primaries |

The headline pair is **S2 against S4** (the same number of copies, the same number of server containers for data). S1 and S3 are the single-node floors. S4 spreads writes over three primaries and S2 sends all of them to one; that is what a sharded system is for, and the figures say what it is worth on this machine, not that it is "better".

The PostgreSQL of every system is **the PostgreSQL of the KingresDB release image** (same source, same flags), without any KingresDB extension in `shared_preload_libraries` for S1 and S2. The commands above test the release image of 0.6.0 for PostgreSQL 18; `label.txt` records the image id, its digests and the repository revision.

## 2. What is held equal, and what is stated as different

Held equal (all in `systems/` and read by the scripts; the hash of each file is in the label of a run):

- **PostgreSQL settings:** one file, `systems/pg-common.conf` (`shared_buffers` 1536 MB, `effective_cache_size` 4608 MB, `synchronous_commit = on`, `fsync = on`, `full_page_writes = on`, `wal_level = logical`, `max_wal_size` 8 GB, TLS 1.3, SCRAM). S1 reads it as a configuration file and S2 carries the same values in the Patroni DCS. **S3 and S4 get the same values through the product's own configuration path** at cluster setup, as an operator would (`POST /config/changes/preview`, `POST /config/changes` at the cluster level, `POST /config/restarts`; `kingres-cli config apply` is the same path); what the product refuses or manages is left out and its own text is kept in `settings/config-refused.tsv` of the cell. The scope of the check is **the keys of `pg-common.conf` on every instance the system has, read once after set-up** (S1 over its socket, S2 every node, S3 and S4 every instance of the shard catalog `kingres.node`: the primaries and the standbys, a standby being the instance that becomes primary after a failover); other settings are recorded in `settings-*.tsv` but not compared between the systems, and a listed difference must also match the value (a pattern) it explains. In a trial run the read-out after that equalled the file on every primary instance except `shared_preload_libraries`, which the product requires to hold its own libraries (listed with that reason). Nothing is therefore assumed to be equal: `systems/settings-check.sh` reads `pg_settings` of every instance of every system after it started (plus `pg_db_role_setting` and `pg_stat_replication`), stores the rows in `settings/` of the cell, compares every setting of the file with the instance, and **stops the cell** on a difference that `systems/settings-differences.txt` does not list with its reason. The listed differences are written to `settings/settings-differences.txt` of the cell and belong in any report. Durability is read in the same way (`fsync`, `synchronous_commit`, `full_page_writes`, `synchronous_standby_names` are printed for every instance).
- **Hardware limits per container:** every server container has 6 GB of memory and 5 CPUs (`KGB_SERVER_MEM`, `KGB_SERVER_CPUS`); the client container has 3 GB and 6 CPUs. `campaign-run.sh` **pins them to disjoint CPU sets by default** (`KGB_PIN=1`), the same way for every system: the n-th server of a system has the n-th set of 5 CPUs, the client has 6, etcd, the proxy and a joining fourth server share 3 (etcd and HAProxy therefore run on CPUs outside the limits of S2's two servers). S2 has two data containers and S4 three, so **S4 is given more total CPU and memory than S2 and S1, by design** (three servers is what the product's cluster is); the report states it beside every S4 figure.
- **Security on the client path:** TLS 1.3 and SCRAM for S1, S2 and S4; S3 (a one-server KingresDB cluster) does not turn TLS on for its clients (a finding, `sslmode=prefer`), and the report says so beside every S3 figure.
- **The client:** one container, the same `kingres-bench wallet-run` binary or `pgbench` for every system. S4 is reached with `load_balance_hosts=random` over its three servers, with no proxy. S2 is reached with a connection string that names both nodes (`target_session_attrs=read-write`), with no proxy, in every cell; the fault P4 is measured a second time with the clients behind HAProxy (below).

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

**Known asymmetries that favour one side** (the report repeats them): S2's failover timers can be set lower than S4's 30 s floor (a limit written in the product, not a measured safe minimum); S4 pays two-phase commit for the transfers that cross groups; S2 has one etcd container on the same machine (a confounder named by the design). The Patroni baseline configuration has not been reviewed by an outside expert (decision `P17-P2` of the design); a published comparison must say so. The cells run in the order of the plan (S1, S2, S3, S4) and the repetitions of a cell one after another, so a drift of the machine over the hours of a campaign is not averaged out.

**Which server each system loses in a failover cell.** S2 loses the server of its **one primary**: every write stops until the other node is promoted. S4 loses **one of its three servers**, always `kgb-k2`: the primary of one shard group (and a standby of another group); the other two primaries go on. **S4 never loses server 1.** The cluster is set up on it, so at the start it holds the primary of the map group, and with it the control plane's leader (the server that runs the failovers and the task engine) and the system database; the harness also uses it for set-up, the read-back and the shard catalog. The loss of that server, the leader included, is therefore **not measured**; the cell was not added because the harness would have to move its set-up connection, its catalog reads and its REST calls to another server, and that was not built.

## 3. The workloads (what is run)

All are open source in this folder's parent. `kingres-bench wallet-run` is the transfer workload.

- **W9, transfers with invariants** (the workload issue 119 asks for). `wallets` rows of balance 1000; each client issues transfers at a fixed rate per client (or as fast as it can with rate 0) with **one transfer in flight per client**: a client that waits for a slow or blocked transfer starts the next one late (a closed loop per client, paced by a schedule, not an open loop; `latency_p99_from_due` counts the lateness). A partial outage therefore slows every client that meets the affected part, and the figures of a one-third outage (S4) are not those of an open-loop load. One transfer is one transaction: two balance updates (lower id first) and one row in `transfers` with a **unique reference** (`runid-client-sequence`). A refused attempt (serialization failure, deadlock) or an attempt that ended without an answer (a lost connection, a timeout) is retried up to three times with the **same reference**; a retry that meets its own reference in the unique key counts as acknowledged, because a row with that reference exists where the retry ran. The two kinds are **counted apart everywhere** (`check.json`, `summary.tsv`, `report.json`, the report): **direct**, the `COMMIT` reply reached the client (`check_acknowledged_direct`, `ok_direct`), and **inferred** from the duplicate-key reply (`check_acknowledged_inferred`, `ok_inferred`), and a missing acknowledged transfer says which it was (`check_missing_acknowledged_direct`, `..._inferred`). An inferred acknowledgement is not a commit that any client was told of: a server that committed locally and was later discarded answers it too. After the load the whole data is read back and checked: no reference twice, every acknowledged transfer present and unchanged, no refused transfer present, nothing present that was never sent, **every wallet's balance equal to 1000 plus the sum of the transfers that touch it** (so two wrong balances that cancel in the total are caught), and the total. A transfer that ended without an answer and was never settled is counted as `unknown` and may be present or absent. Any violation makes the run exit 1 and the repetition invalid; it is counted as that repetition's result (section 5). The checks are unit-tested with mutants (a duplicate, a missing acknowledged row, a balance moved between two wallets with an unchanged total, a refused transfer that exists, a transfer never sent, a missing wallet): `go test ./internal/wallet`.
- **W10, rebalance under load** (the issue's own scenario; S4 only). Twelve buckets, three servers, the W9 load running the whole time. `weight`: the weight of server 1 is changed to 2 and a rebalance runs (4/4/4 buckets become 6/3/3). `addnode`: a fourth empty server joins and a rebalance runs; the join and the rebalance are cut apart in the figures (`join_cut_*`). Reported: acknowledged transfers a second, p50, p95 and p99 latency, retries and errors **before, during and after**, the longest time with no acknowledged transfer, the time until the rate is back, the duration of the change, the placement of the buckets before and after, and the W9 invariants on the final data.
- **W9 under failover** (S2 and S4). One fault from outside at a fixed time in a fresh system, with the same four faults as `failover.sh`: P1 `docker kill` of the primary's server, P2 isolation from the network, P3 `kill -9` of the postmaster, P4 `kill -STOP` of the control process (Patroni or `kingresd`). **S2 P4 is run with two client setups, published side by side**: the multi-host string above, and HAProxy checking Patroni's REST endpoint `/primary`, the way Patroni is commonly deployed (after the template of Patroni, `extras/confd/templates/haproxy.tmpl`: `option httpchk HEAD /primary`, `inter 3s fall 3 rise 2 on-marked-down shutdown-sessions`; the check is TLS because the REST API is). The difference matters for this fault: with the multi-host string a retry can reach the old primary, whose PostgreSQL still runs and still looks writable while its Patroni is stopped; HAProxy's check needs an answer from that Patroni. P1 to P3 of S2 are run with the multi-host string only. **The victim stays down until another node is seen as the primary** (S2: another node's Patroni reports the leader role; S4: the shard catalog `kingres.node`, which the routing of the clients uses, names another primary for the victim's group) plus 10 s, or at most `--max-down` 120 s, far above the slowest detection of either system, so that a restart in place cannot pass for a failover; P3 is repaired by the control process itself and no promotion is expected. The cell records who was primary before and after (`primary.txt`, `cell.json`), the events `fault`, `promoted` and `repair`, and reports `failover_observed` (0: no other node became primary before the repair, so the cell measured a restart) and `promoted_after_fault`. Reported: the same before, during and after figures; the system-wide gap (`longest_gap_without_ok`, `first_ok_after_longest_gap`), which for S4 (one group of three) is **the gap of the whole system and stays short while one third of the wallets is unavailable**; so, for a partial outage, `disturbed_first`, `disturbed_until` (the last transfer that failed, was unknown or needed a retry), `disturbed_transfers`, `disturbed_failed`, `disturbed_unknown`, `disturbed_wallets` (the source wallets that felt it) and `disturbed_share`, and `rate_recovered_after` (half of the rate before) and `rate90_recovered_after` (90 percent of it). The disturbed figures are taken from the transfers themselves and do not depend on the placement of the buckets; a per-group reading from the bucket map was not built; **the time to restored redundancy** (from the fault, and from the repair: the moment the system reports every node a running standby of its primary again, read once a second; the probe is of the same kind on both systems: S2, every node's Patroni answers from inside its container, one leader, every other node a running replica, a synchronous standby named in the cluster record read from the first node that answers; S4, every server container healthy and still on the benchmark network, and the control plane's record of every standby `ready`, read through the first running server; neither is tied to node 1 or server 1; every read of Patroni is bounded to 2 s, so that a stopped Patroni cannot hold the probe; **"redundancy lost" of S2 P4 and of S4 are not comparable**: on S2 P4 it is the moment Patroni stops answering, while replication may still be whole, and on S4 the moment a server container is no longer healthy or a standby not ready; the probe is a record of the system's own view, not a replication read from the primary), and the W9 invariants.
- **W1 and W2a** (pgbench: single-key reads and writes, a routed tpcb-like transaction) as in the earlier plan, for the throughput and latency floor.

Latency is the time from the first attempt to the acknowledgement (retries included); `latency_p99_from_due` is measured from the time the schedule wanted the transfer to start, so a client that falls behind its schedule shows it (it is the figure to read when a system saturates).

## 4. Pinned versions and the machine

Everything that identifies a run is written, measured and not typed, into `label.txt` of the result directory by `rig/describe.sh` and `rig/describe-run.sh`: CPU model and threads, memory of the machine and of the virtual machine, swap, kernel, file system of the data, transparent huge pages, the Docker server and client versions, runtime and cgroup version, the build image (id, registry digests, creation time, labels), the versions of `postgres`, `pgbench` and `psql`, the etcd image (id and digest), the Patroni image id and its **complete `pip freeze`**, the hashes of `versions.lock`, `pg-common.conf` and of all scripts, the revision of the repository, the hash of the `kingres-bench` binary, the limits of the containers and the pin setting. A run whose label differs in any of these is a different rig for comparison purposes.

`systems/versions.lock` pins Patroni, psycopg and etcd (by tag **and digest**); `systems/patroni-constraints.txt` pins every Python package of the Patroni image (a trial run found that unpinned transitive packages had moved since the lock was written). The Debian packages that `systems/Dockerfile.patroni` installs are **not pinned**; their versions are recorded in `label.txt` (`patroni_apt_packages`). The HAProxy image is pinned by tag and digest in `versions.lock`, and `campaign-run.sh` refuses a measured run of the proxy cell when the digest is missing. The images are referenced by the id of the image you hold, and the registry digests are printed; to repeat a run on the same bytes, pull `kingres/kingres@sha256:<digest of the label>`. `label.txt` holds no host name.

## 5. How a run behaves on your machine

The commands are in "Run it yourself" above. The full plan needs 24 GB of free memory and 60 GB of free disk. To test another build, set `KGB_IMAGE` to it and name its digest in what you report.

`PROOF=1` is for a machine that is not exclusive: every repetition is marked invalid, so a smoke run can never be read as a result. Without it a repetition is run only on a machine that is fit: a one-minute load average below 2 (`LOAD_MAX`), at least 24 GB of memory available, on WSL2 at least 30 GB free on C:, and on the project's own machine no job slot held by others. A machine that is not fit is checked again every 30 s for at most 15 minutes (`PRECHECK_INTERVAL`, `PRECHECK_WAIT`); then the repetition is **not run** and is recorded as invalid with the reason. This holds for every kind of cell, the rebalance cells included. A repetition during which the swap in use grew by more than 1 MiB (`SWAP_GROW_MAX_KB`) or a job slot of others appeared is invalid and run again, three times in all. The orchestrator can be stopped and started again: a repetition that has its result (a valid one, or one with a violation of an invariant) is not run again, and no directory of evidence is written over or removed. `--only REGEX` runs the cells whose id matches (`wl__`, `fw__`, `rb__` prefixes; for example `--only 'wl__w9__s4'`).

Under `PROOF=1` `report.md` shows **no figures** (every repetition is invalid): read `cells/*/rep1*/summary.tsv` as shown above. When you are done, remove what the run left: `docker rm -f kgb-client`, `docker network rm kgb-net`, `docker image rm` of the `kgb-patroni:<id>` image, and the directory `$KGB_DATA` (it holds throw-away keys of the run, and files owned by root that the client container wrote: `sudo rm -rf "$KGB_DATA"`).

**Same kernel.** The events are read from `/proc/uptime` of the shell that runs the scripts, the load reads `/proc/uptime` inside the client container: one clock only when the Docker daemon runs in the same kernel as that shell (Docker Engine in the same Linux host or WSL2 distribution). Docker Desktop's own virtual machine, a remote Docker context or an lxcfs-virtualised uptime break it. A cell starts with `kgb_clock_check` (a difference above 0.5 s stops it), `wallet-run` stops when `/proc/uptime` cannot be read, and `wallet-report` refuses a run without `start_uptime_ns` or an event more than 60 s outside the run. The resolution is 10 ms (the file has centiseconds) and the file is CLOCK_BOOTTIME while the load measures with CLOCK_MONOTONIC: equal unless the machine is suspended.

**Tools and variables.** The scripts need `bash`, `docker` (cgroup v2), `curl`, `openssl`, `awk`, `sed` and `grep`; `psql` is used inside the client and server images only. `KINGRES_BENCH_BIN` is the path of the built binary (the orchestrator exports it as `KGB_BENCH_BIN` for the scripts). The label records the repository revision with `git`; when the tree is not a git checkout set `KGB_REPO_REVISION`. A locally built image has no registry digest: the label then says so, and a published run must name the digest of the image it pulled (`docker image inspect --format '{{index .RepoDigests 0}}'`) in its notes. The memory figures and the durations are estimates from one 24-CPU machine with 32 GB; the smoke profile was not tried on a smaller one.

**Reading a result directory.** `label.txt` is the machine and build description. A repetition is valid only with a `meta.json` that says `"valid":true`; a repetition without `meta.json`, a directory `rep<k>-failed<n>` or `rep<k>-invalid<n>`, and any repetition whose summary reports `check_violations` above 0 (or a duplicate, a missing acknowledged transfer, a wrong balance or a total mismatch) is invalid: `campaign-report` lists it first, with the examples of `check.json`, and never takes a median of it. **A violation of an invariant is recorded and counted as the result of its repetition**: it is never run again, the cell goes on with its next repetition, and the same holds for every system. The report gives the count in the cell heading and lists the violating repetitions with their checks and their failover figures. A repetition whose run fails for another reason (the system did not come up, a step timed out, the read-back did not work) is tried three times in all and the failed tries stay as evidence; after three failures the cell stops. `meta.json` carries a machine-readable `kind` (`violation` or `failure`); a gate before a cell (the system does not come up, the settings or the clock check fails) makes that cell invalid and the campaign goes on with the next one. A repetition that is valid but whose first read-back saw a violation that the second read did not is listed in the findings too. A table of a cell has this form (no real figures here):

```
### s4, max (3 valid repetition(s), 0 invalid)
_One developer machine, WSL2, not a production benchmark: ..._
| figure | n | median | min | max | unit |
| tps | 3/3 | <median> | <min> | <max> | tx/s |
| check_violations | 3/3 | 0 | 0 | 0 | findings |          (the median column of a check figure is the maximum)
| redundancy_not_restored | 3/3 | yes in 1 of 3 | 0 | 1 | bool |   (a yes/no figure is counted, not averaged)
| redundancy_restored_after_fault | 2/3 | <median of 2> | ... |       (n says how many repetitions reported the figure)
```

## 6. The smoke profile and what it must show

`campaigns/smoke119.plan` runs W9 for 45 seconds on each of S1, S2, S3 and S4, one failover cell on S2 and one rebalance on S4 with 1,200 wallets. **Expected correctness result on every system, whatever the speed:** `check_violations 0`, `check_duplicate_refs 0`, `check_missing_acknowledged 0`, `check_wrong_balances 0`, `check_total_mismatch 0`, and `check_acknowledged` (the sum of `check_acknowledged_direct` and `check_acknowledged_inferred`) equal to the transfers sent minus the few `unknown` ones (zero without a fault). A fault cell may show `unknown` transfers and retries; the violations stay 0. The buckets of the W10 weight change go from 4/4/4 to 6/3/3. Speeds are not expected to match ours: the smoke profile validates the setup, not the performance. A violation, or a `ROWS-AFFECTED MISMATCH`, is a finding to report with the raw files.

## 7. The full plan: command and duration

```sh
bash kingres/bench/campaign-run.sh --image "$KGB_IMAGE" --out "$HOME/kgb-119" kingres/bench/campaigns/issue119.plan
```

Expected duration on a 24-CPU machine: **about 15 hours** of exclusive machine time, between about 13 and 18, and up to about 21 if redundancy waits, rebalances and repeated repetitions run to their limits (part A, the transfer workload, about 3.3 h; part B, pgbench, about 3.2 h; part C, 33 failover repetitions on fresh systems, about 5.5 h; part D, rebalances, about 3 h). This is an estimate from the step durations of trial runs; the whole plan has not been run. `campaign-run.sh --dry-run` lists the cells. Nothing else may run on the machine. Disk: about 40 GB of file system at the peak, and 1 to 2 GB of results.

## 8. The result directory and how the tables are rebuilt

```
label.txt                                   the label, machine and build description (section 4)
log.txt                                     the orchestrator's log (stderr)
cells/<workload>__<system>__<tag>/rep<k>/   one repetition (workload cells, rb and fw cells too; a proxy cell is <profile>-haproxy-<fault>)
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
    ../rep<k>-failed<n>, rep<k>-invalid<n>  every failed or invalid try, never written over
report.md                                   the draft report, written at the end
```

Rebuild the tables from the raw files without rerunning anything:

```sh
"$HOME/kingres-bench" campaign-report -dir "$HOME/kgb-119" > report.md        # every table, medians, minima and maxima over the valid repetitions
"$HOME/kingres-bench" wallet-report -dir cells/w10__s4__weight/rep1 -events cells/w10__s4__weight/rep1/events.tsv -begin change_begin -end change_end   # the windows of one repetition from its ops.jsonl
```

The invariant check itself needs the database rows and is not recomputed from `ops.jsonl`; its result and examples are in `check.json`.

## 9. What has been tried, and what has not

Trial runs on one WSL2 machine showed that the load, the read-back, the checks, the failover cells and the rebalance cells run from end to end, and led to fixes of the tool. On 2026-12-29 the smoke profile and the longer check `campaigns/smoke119r2.plan` (the faults P2, P3 and P4 on S2 and S4, S2 P4 with both client setups) ran from end to end on a release candidate of 0.6.0 for PostgreSQL 18; the smoke profile gave the result of section 6 on every system. Both ran with `PROOF=1`, so they show that the tool works and are not results. **The full plan has not been run.** The checks of the machine (which `PROOF=1` leaves out) and the continuing of a stopped run are tested against stubs and by unit tests only.

Two limits found in trial runs stay:

- The wall clock of a WSL2 machine can run fast or slow against the monotonic clock, so events are read from `/proc/uptime`. The older scripts `failover.sh` and `w7-move.sh` still use the wall clock, and `campaign-run.sh` **refuses** the plan kinds `fo` and `mv` that call them.
- About the product, not changed: with a transfer load several times that of the plan running during a rebalance, the bucket moves failed and were tried again until the task failed. The cause was not diagnosed. The plan has a deliberate high-load cell (`weight-hi`), and a failed rebalance is recorded as a result (`rebalance_state_is_done 0`).

A figure of P2 (isolation) is valid only from a revision that reconnects the container with its old address, as this one does.

**The fault P4 on S2, and the note that goes with it.** P4 stops the primary's Patroni while its PostgreSQL runs on, so for a time an old primary and a new one can both be up, and a transaction committed only on the old one can be lost when it is rewound. It is run with both client setups (section 3). `campaign-report` prints, with the client setup, under every S2 P4 cell, above the comparison of the two setups and in the findings that name the cell: *Patroni ran without a watchdog because this harness configures no watchdog. Patroni's documentation describes a watchdog as an extra safety layer for a primary whose Patroni no longer works. This result says nothing about Patroni with a watchdog.* A test keeps it there. Quote an S2 P4 result only with this text. A run with a watchdog (`/dev/watchdog`, `watchdog: mode: required`) is a different measurement, and the note must then be changed with the configuration.

A missing acknowledged transfer must be read with its kind: **direct** (the client got the `COMMIT` reply) or **inferred** (from the duplicate-key reply of a retry; section 3). The two are not the same claim.

**`promoted` is not the same instant on the two systems.** On S2 it is the moment another node's Patroni reports the leader role; on S4 it is the moment the shard catalog names another primary for the victim's group (what the routing of the clients follows; the control plane's failover report is written later, when its task ends, and is recorded as `failover_report`). Do not subtract `promoted_after_fault` between the systems. The resolution of both is about 1 s. P3 is expected to show no failover. `disturbed_until` is the last disturbed transfer of the run and one stray retry moves it; `disturbed_until_above_noise` counts only seconds with more than twice the retries per second of the window before the event, and `rate90_recovered_after` must be read with `before_share_seconds_below_90`.

**Error counts are not comparable.** A system that fails fast (`failed`) and one that fails slowly (`unknown`) differ in failure mode, not in score; latency percentiles are over acknowledged transfers only.

## 10. What is not claimed

No claim of absolute capacity, no claim that sharding is faster for any workload (W9 on S4 pays for distributed transactions), no result for a machine other than the one named in its label, and no figure from a repetition marked invalid. The failure injection is container-level (a `docker kill` is not a power loss; the page cache survives), so the power-off row shows how fast the control plane reacts, not what a real power failure does to unflushed data. Every limit of the harness is in `kingres/docs/design/benchmark-chaos-phase17.md`.

## 10. How to report results, or a fault of the tool

Open a new issue at <https://github.com/KingresDB/Kingres/issues> and attach the result directory, or at least `label.txt`, `report.md`, `log.txt` and, of every repetition you speak about, `summary.tsv`, `meta.json`, `check.json` and the `.log` file. Say what you changed (pins, limits, plan, Patroni configuration) and name the image digest. Look through the files first: they are meant to hold no host name and the passwords of the systems are fixed throw-away ones, but paths of your home directory, and so your user name, appear in logs. Do not attach `$KGB_DATA`: it holds private keys of the run.

The project does not merge figures of different machines into one table.
