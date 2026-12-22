#!/usr/bin/env bash
#
# kingres/bench/w9-failover.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# One cell of the failover comparison under the transfer workload W9 (issue 119): a fresh S2 (Patroni) or S4 (KingresDB), the wallet clients running, ONE
# fault from outside at a fixed time (the four faults of failover.sh, P1 to P4, the same commands), then
#   - throughput, p50/p95/p99 latency, retries and errors before, during and after (wallet-report),
#   - the time to the first acknowledged transfer started after the fault and the longest gap without one,
#   - the time to restored redundancy: from the fault, and from the repair, to the moment the system reports every node a running standby of its
#     primary again (s2-patroni.sh ready, kingres-cluster.sh ready), read once per second in the background,
#   - the invariants of W9 on the final data (duplicate references, missing acknowledged transfers, wrong individual balances).
# The register workload and the M1 figure of failover.sh stay what they were; this script is the same fault procedure with another load and the
# redundancy measure. A fresh system per cell, as there.
#
# P1 kills the container of the primary's server and, with --restart-after N (default 30), starts it again N seconds later (the repair); 0 leaves it dead,
# and then redundancy is never restored in the 2-copy topology (reported as not restored). P2 and P4 are healed after --heal seconds. P3 is repaired by the
# system itself (the control process restarts the instance).
#
# Usage: w9-failover.sh --system s2|s4 --fault P1|P2|P3|P4 --out DIR [--profile defaults|equal|floor] [--topology 2c|3h] [--seconds 240] [--fault-at 60]
#                       [--heal 75] [--restart-after 30] [--redundancy-wait 900] [--failover-timeout 30] [--wallets 1200] [--clients 16]
#                       [--rate-per-client 3] [--buckets 12] [--keep]
# Needs KGB_IMAGE, KGB_BENCH_BIN and the owner's go-ahead. Output: DIR/summary.tsv, DIR/cell.json, the raw files of the run (ops.jsonl, events.tsv, ...).
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=rig/go-ahead.sh
. "${here}/rig/go-ahead.sh"
bench_require_go
# shellcheck source=systems/common.sh
. "${here}/systems/common.sh"

system="" fault="" out="" profile=defaults topo=2c seconds=240 fault_at=60 heal=75 restart_after=30 rwait=900 ftimeout=30 wallets=1200 clients=16 rpc=3 buckets=12 keep=0
while [ $# -gt 0 ]; do
  case "$1" in
    --system) system="$2"; shift 2 ;;
    --fault) fault="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --profile) profile="$2"; shift 2 ;;
    --topology) topo="$2"; shift 2 ;;
    --seconds) seconds="$2"; shift 2 ;;
    --fault-at) fault_at="$2"; shift 2 ;;
    --heal) heal="$2"; shift 2 ;;
    --restart-after) restart_after="$2"; shift 2 ;;
    --redundancy-wait) rwait="$2"; shift 2 ;;
    --failover-timeout) ftimeout="$2"; shift 2 ;;
    --wallets) wallets="$2"; shift 2 ;;
    --clients) clients="$2"; shift 2 ;;
    --rate-per-client) rpc="$2"; shift 2 ;;
    --buckets) buckets="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    *) die "unknown option $1" ;;
  esac
done
case "${system}" in s2 | s4) ;; *) die "--system is s2 or s4" ;; esac
case "${fault}" in P1 | P2 | P3 | P4) ;; *) die "--fault is P1, P2, P3 or P4" ;; esac
[ -n "${out}" ] || die "--out is required"
if [ -z "${KGB_BENCH_BIN:-}" ] || [ ! -x "${KGB_BENCH_BIN}" ]; then die "KGB_BENCH_BIN is not set to the kingres-bench binary"; fi
mkdir -p "${out}"
: >"${out}/events.tsv"
# The events are read from /proc/uptime (centiseconds, in nanoseconds), the clock the load runs on: the wall clock of a WSL2 machine is slewed and was found 5 percent
# fast against the monotonic clock in a pilot, so a wall-clock event cannot be placed in the load's own time. Durations between events are differences of this clock too.
now_ns() { local u; u="$(cut -d" " -f1 /proc/uptime)"; printf '%s0000000' "${u//./}"; }
event() { printf '%s\t%s\n' "$1" "$(now_ns)" >>"${out}/events.tsv"; }

down_script=s2-patroni.sh
[ "${system}" = s4 ] && down_script=kingres-cluster.sh
sysctl_="${here}/systems/${down_script}"
cleanup() { kgb_client_stop_loads; if [ "${keep}" = 0 ]; then "${sysctl_}" down >/dev/null 2>&1 || true; fi; }
"${sysctl_}" down >/dev/null 2>&1 || true
trap cleanup EXIT

# 1. a fresh system
if [ "${system}" = s2 ]; then
  "${sysctl_}" up --topology "${topo}" --profile "${profile}"
  dsn="$("${sysctl_}" connstr)"; setup_dsn="${dsn}"
  victim="kgb-pg$("${sysctl_}" primary)"
  dist=""
else
  "${sysctl_}" up --servers 3 --failover-timeout "${ftimeout}" --buckets "${buckets}"
  dsn="$("${sysctl_}" connstr)"; setup_dsn="$("${sysctl_}" setup-connstr)"
  victim="kgb-k2"
  dist="-distributed -buckets ${buckets}"
fi
kgb_bench_sync
kgb_client_up
kgb_client_stop_loads # a load left by an earlier cell must not write into this system
note "fault ${fault} on ${victim} of ${system}"

# 2. the load, in the background of the client; the fault clock starts when the load has set up and started
cdir=/out/w9fo
docker exec kgb-client sh -c "rm -rf ${cdir}; mkdir -p ${cdir}"
docker exec -d kgb-client sh -c "kingres-bench wallet-run -dsn '${dsn}' -setup-dsn '${setup_dsn}' ${dist} -wallets ${wallets} -clients ${clients} -rate ${rpc} -seconds ${seconds} -out ${cdir} > ${cdir}/check.stdout.json 2> ${cdir}/wallet-run.stderr"
for _ in $(seq 1 600); do docker exec kgb-client test -s ${cdir}/start.json 2>/dev/null && break; sleep 1; done
docker exec kgb-client test -s ${cdir}/start.json || die "the wallet load did not start: $(docker exec kgb-client cat ${cdir}/wallet-run.stderr 2>/dev/null | head -3)"
event load_start
sleep "${fault_at}"

# redundancy poll: first the moment the system reports itself degraded, then the moment it reports whole again (both read once a second)
poll_redundancy() {
  local deadline=$(( $(date +%s) + rwait )) degraded=0
  while [ "$(date +%s)" -lt "${deadline}" ]; do
    if "${sysctl_}" ready >/dev/null 2>&1; then
      if [ "${degraded}" = 1 ]; then event redundancy_restored; return 0; fi
    elif [ "${degraded}" = 0 ]; then
      degraded=1; event redundancy_degraded
    fi
    sleep 1
  done
  return 0
}

# 3. the fault, with its wall time taken immediately before the command (the same commands as failover.sh)
case "${fault}" in
  P1) event fault; docker kill "${victim}" >/dev/null ;;
  P2) event fault; docker network disconnect "${KGB_NET}" "${victim}" ;;
  P3)
    # shellcheck disable=SC2016 # the commands run inside the container
    if [ "${system}" = s2 ]; then pidcmd='head -1 /pgdata/data/postmaster.pid'; else pidcmd='for f in /var/lib/kingres/instances/*/pgdata/postmaster.pid; do p=$(sed -n 4p "$f"); if [ "$p" = 5432 ]; then head -1 "$f"; fi; done; true'; fi
    pid="$(docker exec "${victim}" sh -c "${pidcmd}")"
    [ -n "${pid}" ] || die "no postmaster found in ${victim}"
    event fault; docker exec "${victim}" kill -9 "${pid}"
    ;;
  P4)
    if [ "${system}" = s2 ]; then pname=patroni; else pname=kingresd; fi
    pid="$(docker exec "${victim}" sh -c "pgrep -f '${pname}' | head -1" || true)"
    [ -n "${pid}" ] || die "no ${pname} process in ${victim}"
    event fault; docker exec "${victim}" kill -STOP "${pid}"
    ;;
esac
poll_redundancy &
poll_pid=$!
case "${fault}" in
  P1) if [ "${restart_after}" -gt 0 ]; then sleep "${restart_after}"; event repair; docker start "${victim}" >/dev/null; fi ;;
  P2) sleep "${heal}"; event repair; docker network connect "${KGB_NET}" "${victim}" || true ;;
  P3) event repair ;;
  P4) sleep "${heal}"; event repair; docker exec "${victim}" kill -CONT "${pid}" || true ;;
esac

# 4. the end of the load, the redundancy poll, the files
for _ in $(seq 1 $((seconds + 300))); do docker exec kgb-client test -s ${cdir}/run.json 2>/dev/null && break; sleep 1; done
docker exec kgb-client test -s ${cdir}/run.json || die "the wallet load left no result: $(docker exec kgb-client head -3 ${cdir}/wallet-run.stderr 2>/dev/null)"
wait "${poll_pid}" || true
docker cp "${out}/events.tsv" kgb-client:${cdir}/events.tsv >/dev/null
docker exec kgb-client kingres-bench wallet-report -dir ${cdir} -events ${cdir}/events.tsv -begin fault -end fault -warmup 10 -settle 15 >/dev/null
docker cp kgb-client:${cdir}/. "${out}/" >/dev/null
docker exec kgb-client rm -rf ${cdir}

# redundancy figures: seconds from the fault and from the repair (an event that never came is reported as not restored)
ev() { awk -F'\t' -v n="$1" '$1 == n { print $2 }' "${out}/events.tsv" | tail -1; }
f_ns="$(ev fault)"; d_ns="$(ev redundancy_degraded)"; r_ns="$(ev redundancy_restored)"; rep_ns="$(ev repair)"
grep -v '^$' "${out}/summary.tsv" >"${out}/summary.whole.tsv" || true
{
  cat "${out}/summary.whole.tsv"
  cat "${out}/summary-phases.tsv"
  if [ -n "${d_ns}" ]; then printf 'redundancy_lost_after\t%s\ts\n' "$(awk -v a="${d_ns}" -v b="${f_ns}" 'BEGIN { printf "%.1f", (a - b) / 1e9 }')"; else printf 'redundancy_never_degraded\t1\tbool\n'; fi
  if [ -n "${r_ns}" ]; then
    printf 'redundancy_restored_after_fault\t%s\ts\n' "$(awk -v a="${r_ns}" -v b="${f_ns}" 'BEGIN { printf "%.1f", (a - b) / 1e9 }')"
    [ -z "${rep_ns}" ] || printf 'redundancy_restored_after_repair\t%s\ts\n' "$(awk -v a="${r_ns}" -v b="${rep_ns}" 'BEGIN { printf "%.1f", (a - b) / 1e9 }')"
    printf 'redundancy_not_restored\t0\tbool\n'
  elif [ -n "${d_ns}" ]; then
    printf 'redundancy_not_restored\t1\tbool\n'
  fi
} >"${out}/summary.tsv"
rm -f "${out}/summary.whole.tsv"
{
  printf '{"image":"%s","system":"%s","fault":"%s","victim":"%s","profile":"%s","topology":"%s","seconds":%s,"fault_at_s":%s,"heal_s":%s,"restart_after_s":%s,' "${KGB_IMAGE_ID}" "${system}" "${fault}" "${victim}" "${profile}" "${topo}" "${seconds}" "${fault_at}" "${heal}" "${restart_after}"
  printf '"check":%s,"report":%s}\n' "$(cat "${out}/check.json")" "$(cat "${out}/report.json")"
} >"${out}/cell.json"
cat "${out}/summary.tsv"
if [ "$(sed -n 's/^check_violations\t\([0-9]*\).*/\1/p' "${out}/summary.tsv" | head -1)" != 0 ]; then die "the invariants of W9 found a violation: see ${out}/check.json"; fi
